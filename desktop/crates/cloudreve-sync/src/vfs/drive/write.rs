use super::*;

impl Drive {
    // ---------------------------------------------------------------- local changes

    pub(super) fn change_row(path: &str, node: &Node, change: &Change) -> ChangeRow {
        ChangeRow {
            path: path.to_string(),
            key: change.cell.key(),
            file_id: node.remote.as_ref().map(|r| r.id.clone()),
            base: node.remote.as_ref().map(|r| r.version.clone()),
            local_only: change.local_only as i32,
            open: (node.writers > 0) as i32,
            size: node.size as i64,
            mtime: unix(node.mtime),
        }
    }

    /// Record the change of node `ino` as it is now (its row and its content's chunk map).
    /// Serialized, so an older picture never lands after a newer one.
    pub(crate) fn persist_change(&self, ino: u64) -> Result<(), Errno> {
        let _one = self.persist_lock.lock().unwrap_or_else(|e| e.into_inner());
        let (row, cell) = {
            let tree = self.tree();
            let Some(node) = tree.nodes.get(&ino) else { return Ok(()) };
            let (Some(change), Some(path)) = (node.change.as_ref(), tree.path(ino)) else { return Ok(()) };
            (Self::change_row(&path, node, change), change.cell.clone())
        };
        let (content, count, map_changed) = {
            let state = cell.lock();
            if state.key != row.key {
                // An upload ended since then, `commit` in upload.rs records it.
                return Ok(());
            }
            (state.row(), state.map_changes, state.map_changes != state.saved_map)
        };
        if map_changed {
            // A local change is recorded in any case, nothing else has it.
            cell.on_disk();
        }
        self.store.save_change_and_content(&row, &content).map_err(|e| {
            tracing::error!(target: "vfs", error = %e, path = %row.path, "Failed to record a local change");
            Errno::EIO
        })?;
        let mut state = cell.lock();
        state.saved_map = state.saved_map.max(count);
        if state.key == row.key {
            state.recorded = true;
        }
        Ok(())
    }

    /// Make `cell` (open on `ino`) the local change of the file, recorded before the first
    /// write is answered. The change starts from the version the cell holds (the one the
    /// program opened), not from what a later listing says.
    fn begin_change(&self, ino: u64, cell: &Arc<Cell>) -> Result<(), Errno> {
        if self.stopping.load(Ordering::SeqCst) {
            return Err(Errno::EIO);
        }
        let old_key = {
            let mut tree = self.tree();
            let path = tree.path(ino).unwrap_or_default();
            let node = tree.nodes.get_mut(&ino).ok_or(Errno::ENOENT)?;
            match &node.change {
                Some(c) if Arc::ptr_eq(&c.cell, cell) && cell.lock().changed => return Ok(()),
                // A handle with an old copy while another copy holds the change.
                Some(c) if !Arc::ptr_eq(&c.cell, cell) => return Err(Errno::EIO),
                _ => {}
            }
            // Under the tree lock, so an upload that finishes now cannot undo it.
            let old_key = self.contents.make_changed(cell).map_err(|e| {
                tracing::error!(target: "vfs", error = %e, "Failed to start a local change");
                Errno::EIO
            })?;
            let (file_id, version) = {
                let mut state = cell.lock();
                state.path = path;
                (state.file_id.clone(), state.version.clone())
            };
            if !file_id.is_empty() {
                node.remote = Some(Remote { id: file_id, version });
            }
            if node.change.is_none() {
                node.change = Some(Change {
                    cell: cell.clone(),
                    local_only: names::is_local_only(&node.name),
                    due: None,
                    failed: None,
                    attempts: 0,
                    recovered: false,
                    copied: None,
                });
            }
            old_key
        };
        if let Some(old) = old_key {
            let _ = self.store.delete_content(&old);
        }
        self.persist_change(ino)
    }

    /// Whether a write must take the slow way: the file is no local change yet, or the write
    /// touches chunks of the server version not loaded yet (partly: they are loaded first;
    /// fully: the chunk map is recorded before the write is answered, so a crash cannot later
    /// fill them with the server's bytes).
    pub(crate) fn write_needs_work(&self, cell: &Cell, offset: u64, len: u64) -> bool {
        let state = cell.lock();
        !state.changed
            || !state.recorded
            || state.map_changes != state.saved_map
            || !state.missing_runs(offset, offset + len).is_empty()
    }

    /// Write to an open file (slow way). `expired`: the program got its answer already (a
    /// late write must not land over a newer one).
    pub(crate) async fn write(
        self: &Arc<Self>,
        ino: u64,
        cell: Arc<Cell>,
        offset: u64,
        data: Vec<u8>,
        expired: impl Fn() -> bool,
    ) -> Result<u32, Errno> {
        let end = offset + data.len() as u64;
        let remote_len = cell.lock().remote_len;
        for chunk in partly_written_missing(&cell, offset, end, remote_len) {
            let path = self.tree().path(ino).unwrap_or_else(|| cell.lock().path.clone());
            self.ensure_range(&cell, &path, chunk * CHUNK, (chunk + 1) * CHUNK).await?;
        }
        for _ in 0..3 {
            if expired() {
                return Err(Errno::EIO);
            }
            self.begin_change(ino, &cell)?;
            loop {
                match self.write_now(ino, &cell, offset, &data) {
                    // An upload snapshot runs: wait a moment (the deadline still holds).
                    Err(e) if e == GATE_BUSY && !expired() => tokio::time::sleep(Duration::from_millis(50)).await,
                    Err(e) if e == NOT_CHANGED => break,
                    Err(e) => return Err(e),
                    Ok(written) => {
                        // Chunks of the server version this write filled: recorded first.
                        self.persist_change(ino)?;
                        return Ok(written);
                    }
                }
            }
        }
        Err(Errno::EIO)
    }

    /// The write itself. Fails with `NOT_CHANGED` if the file is no local change (anymore):
    /// the caller starts one and tries again.
    pub(crate) fn write_now(&self, ino: u64, cell: &Arc<Cell>, offset: u64, data: &[u8]) -> Result<u32, Errno> {
        use std::os::unix::fs::FileExt;
        if super::free_space(&self.info.data_dir) < DISK_RESERVE {
            return Err(Errno::ENOSPC);
        }
        let end = offset + data.len() as u64;
        {
            // A FUSE thread never waits for an upload snapshot.
            let Ok(_gate) = cell.gate.try_read() else { return Err(GATE_BUSY) };
            let mut state = cell.lock();
            if self.stopping.load(Ordering::SeqCst) || state.dropped {
                return Err(Errno::EIO);
            }
            if !state.changed {
                return Err(NOT_CHANGED);
            }
            cell.file.write_all_at(data, offset).map_err(Errno::from)?;
            let remote_len = state.remote_len;
            let (first, last) = super::chunks::chunks_of(offset, end.min(remote_len));
            if (first..last).any(|c| !state.chunks.get(c)) {
                state.chunks.set_range(first, last);
                state.map_changes += 1;
            }
            state.writes += 1;
        }
        let mut tree = self.tree();
        if let Some(node) = tree.nodes.get_mut(&ino) {
            node.size = node.size.max(end);
            node.mtime = SystemTime::now();
        }
        Ok(data.len() as u32)
    }

    /// `truncate`, `chmod`, `utimens`. Only size and mtime matter, and only for files.
    pub(crate) async fn setattr(
        self: &Arc<Self>,
        ino: u64,
        size: Option<u64>,
        mtime: Option<SystemTime>,
        fh: Option<u64>,
    ) -> Result<FileAttr, Errno> {
        let is_dir = self.tree().nodes.get(&ino).ok_or(Errno::ENOENT)?.is_dir;
        if let (Some(size), false) = (size, is_dir) {
            if self.read_only.load(Ordering::SeqCst) {
                return Err(Errno::EROFS);
            }
            let (cell, opened_here) = match fh.and_then(|fh| self.handle_cell(fh).ok()) {
                Some((_, cell, _)) => (cell, false),
                None => (self.cell_for(ino)?.0, true),
            };
            let mut result = self.truncate(ino, &cell, size);
            for _ in 0..200 {
                if result != Err(GATE_BUSY) {
                    break;
                }
                tokio::time::sleep(Duration::from_millis(50)).await;
                result = self.truncate(ino, &cell, size);
            }
            if opened_here {
                self.release_cell(&cell);
                self.schedule_upload(ino);
            }
            result?;
        }
        if let Some(mtime) = mtime {
            let changed = {
                let mut tree = self.tree();
                match tree.nodes.get_mut(&ino) {
                    Some(node) if node.change.is_some() => {
                        node.mtime = mtime;
                        true
                    }
                    _ => false,
                }
            };
            if changed {
                self.persist_change(ino)?;
            }
        }
        self.getattr(ino)
    }

    pub(crate) fn truncate(&self, ino: u64, cell: &Arc<Cell>, size: u64) -> Result<(), Errno> {
        for _ in 0..3 {
            self.begin_change(ino, cell)?;
            let Ok(_gate) = cell.gate.try_read() else { return Err(GATE_BUSY) };
            let mut state = cell.lock();
            if self.stopping.load(Ordering::SeqCst) || state.dropped {
                return Err(Errno::EIO);
            }
            if !state.changed {
                continue;
            }
            cell.file.set_len(size).map_err(Errno::from)?;
            state.remote_len = state.remote_len.min(size);
            state.writes += 1;
            state.map_changes += 1;
            drop(state);
            drop(_gate);
            {
                let mut tree = self.tree();
                if let Some(node) = tree.nodes.get_mut(&ino) {
                    node.size = size;
                    node.mtime = SystemTime::now();
                }
            }
            return self.persist_change(ino);
        }
        Err(Errno::EIO)
    }

    /// Plan the upload of a closed change.
    pub(crate) fn schedule_upload(&self, ino: u64) {
        {
            let mut tree = self.tree();
            let Some(node) = tree.nodes.get_mut(&ino) else { return };
            if node.writers > 0 {
                return;
            }
            let Some(change) = node.change.as_mut() else { return };
            change.due = Some(Instant::now() + UPLOAD_DELAY);
            change.attempts = 0;
            change.failed = None;
        }
        let _ = self.persist_change(ino);
        self.upload_wake.notify_one();
    }

    pub(crate) fn release(&self, fh: u64) {
        let Some(handle) = self.handles().remove(&fh) else { return };
        self.release_cell(&handle.cell);
        // A file read while open may have passed the limit; it can go now.
        let _ = super::make_room(0);
        if !handle.write {
            return;
        }
        // Closed after the end: whether the program was done is not known, its change stays "open".
        if self.stopping.load(Ordering::SeqCst) {
            return;
        }
        let closed = {
            let mut tree = self.tree();
            match tree.nodes.get_mut(&handle.ino) {
                Some(node) => {
                    node.writers = node.writers.saturating_sub(1);
                    node.writers == 0 && node.change.is_some()
                }
                None => false,
            }
        };
        if closed {
            self.schedule_upload(handle.ino);
        }
    }

    pub(crate) fn fsync(&self, ino: u64, fh: u64) -> Result<(), Errno> {
        let (_, cell, _) = self.handle_cell(fh)?;
        cell.file.sync_all().map_err(|e| {
            cell.lose();
            Errno::from(e)
        })?;
        self.persist_change(ino)?;
        // Without its record the file would be removed at the next start.
        self.store.sync().map_err(|e| {
            tracing::error!(target: "vfs", error = %e, "A local change is not safe on the disk");
            Errno::EIO
        })
    }

    /// A new file (only local until it is closed and uploaded).
    pub(crate) async fn create(self: &Arc<Self>, parent: u64, name: &str) -> Result<(FileAttr, u64), Errno> {
        self.check_writable()?;
        if parent == ROOT && names::is_trash_name(name) {
            return Err(Errno::EPERM);
        }
        self.ensure_listing(parent, false).await?;
        let path = {
            let tree = self.tree();
            if tree.child(parent, name).is_some() {
                return Err(Errno::EEXIST);
            }
            names::join(&tree.path(parent).ok_or(Errno::ENOENT)?, name)
        };
        let cell = self.contents.new_local(&path).map_err(|_| Errno::EIO)?;
        cell.lock().open = 1;
        let ino = {
            let mut tree = self.tree();
            if tree.child(parent, name).is_some() {
                drop(tree);
                self.contents.remove(&cell);
                return Err(Errno::EEXIST);
            }
            let mut node = Node::new(parent, name, false);
            node.writers = 1;
            node.change = Some(Change {
                cell: cell.clone(),
                local_only: names::is_local_only(name),
                due: None,
                failed: None,
                attempts: 0,
                recovered: false,
                copied: None,
            });
            tree.add(parent, node)
        };
        if let Err(e) = self.persist_change(ino) {
            self.discard_new(ino);
            return Err(e);
        }
        let fh = self.next_fh.fetch_add(1, Ordering::SeqCst);
        self.handles().insert(fh, Handle { ino, cell, write: true, last_end: AtomicU64::new(0) });
        Ok((self.getattr(ino)?, fh))
    }

    /// Take back a new file the program never got (its `create` came too late).
    pub(crate) fn discard_new(&self, ino: u64) {
        let (path, change) = {
            let mut tree = self.tree();
            let path = tree.path(ino);
            tree.detach(ino);
            (path, tree.nodes.get_mut(&ino).and_then(|n| n.change.take()))
        };
        self.handles().retain(|_, h| h.ino != ino);
        if let Some(change) = change {
            self.contents.remove(&change.cell);
            let _ = self.store.delete_content(&change.cell.key());
        }
        if let Some(path) = path {
            let _ = self.store.delete_change(&path);
        }
    }
}

/// The chunks a write covers partly that are not loaded yet.
fn partly_written_missing(cell: &Cell, start: u64, end: u64, remote_len: u64) -> Vec<u64> {
    let state = cell.lock();
    partly_written(start, end, remote_len)
        .into_iter()
        .filter(|chunk| !state.chunks.get(*chunk))
        .collect()
}
