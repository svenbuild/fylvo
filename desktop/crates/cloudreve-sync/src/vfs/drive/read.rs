use super::*;
use tokio::sync::OwnedMutexGuard;

impl Drive {
    // ---------------------------------------------------------------- content

    /// The content of a file for reading or writing: its local change, or the cached copy of
    /// its server version. Counted as open.
    pub(crate) fn cell_for(&self, ino: u64) -> Result<(Arc<Cell>, String), Errno> {
        let tree = self.tree();
        let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
        if node.is_dir {
            return Err(Errno::EISDIR);
        }
        let path = tree.path(ino).unwrap_or_default();
        if let Some(change) = &node.change {
            change.cell.lock().open += 1;
            return Ok((change.cell.clone(), path));
        }
        let remote = node.remote.as_ref().ok_or(Errno::EIO)?;
        let cell = self
            .contents
            .clean(&remote.id, &remote.version, node.size, &path, true)
            .map_err(|e| {
                tracing::warn!(target: "vfs", error = %e, "Failed to create a cache file");
                Errno::EIO
            })?;
        Ok((cell, path))
    }

    fn close_cell(cell: &Cell) {
        let closed = {
            let mut state = cell.lock();
            state.open = state.open.saturating_sub(1);
            state.open == 0
        };
        if closed {
            cell.stop_ahead();
        }
    }

    pub(super) fn release_cell(&self, cell: &Arc<Cell>) {
        Self::close_cell(cell);
        let wanted = {
            let mut state = cell.lock();
            state.last_used = now_secs();
            !state.dropped && state.open == 0 && !state.changed && state.loaded_bytes() > 0
        };
        if wanted {
            self.save_row(cell);
        }
    }

    /// Record a cell. No chunk counts as loaded before its bytes are on the disk.
    pub(crate) fn save_row(&self, cell: &Cell) {
        self.save_cell(cell);
        if cell.is_lost() {
            return;
        }
        let state = cell.lock();
        if !state.dropped && state.map_changes == state.saved_map {
            let _ = self.store.save_content(&state.row());
        }
    }

    /// Open a file. Returns the handle and whether the kernel may keep its page cache.
    pub(crate) fn open(&self, ino: u64, write: bool, truncate: bool, scanner: bool) -> Result<(u64, bool), Errno> {
        if self.stopping.load(Ordering::SeqCst) {
            return Err(Errno::EIO);
        }
        if write && self.read_only.load(Ordering::SeqCst) {
            return Err(Errno::EROFS);
        }
        let (cell, _path) = self.cell_for(ino)?;
        // The writer counts from here: every record of the change says "open" (after a crash
        // it is kept as a copy, never uploaded over the server file).
        let reopened_change = if write {
            let mut tree = self.tree();
            let node = tree.nodes.get_mut(&ino).ok_or(Errno::ENOENT)?;
            node.writers += 1;
            if let Some(change) = node.change.as_mut() {
                change.due = None;
            }
            node.change.is_some()
        } else {
            false
        };
        let undo = |drive: &Self| {
            // Nothing was loaded: nothing to save, a FUSE thread does not wait for the disk.
            Self::close_cell(&cell);
            if write {
                if let Some(node) = drive.tree().nodes.get_mut(&ino) {
                    node.writers = node.writers.saturating_sub(1);
                }
                drive.schedule_upload(ino);
            }
        };
        let prepared = if write && truncate {
            // Nothing of the old content is needed: also works offline and uncached.
            self.truncate(ino, &cell, 0)
        } else if reopened_change {
            self.persist_change(ino)
        } else {
            Ok(())
        };
        if let Err(e) = prepared {
            undo(self);
            return Err(e);
        }
        let (complete, key) = {
            let state = cell.lock();
            (state.is_complete(), state.key.clone())
        };
        if !complete && (scanner || !self.is_online()) {
            undo(self);
            return Err(if scanner { Errno::EACCES } else { Errno::ENETUNREACH });
        }
        let keep_cache = {
            let mut tree = self.tree();
            match tree.nodes.get_mut(&ino) {
                Some(node) => {
                    let keep = node.change.is_none() && node.last_key.as_deref() == Some(key.as_str());
                    node.last_key = Some(key);
                    keep
                }
                None => false,
            }
        };
        let fh = self.next_fh.fetch_add(1, Ordering::SeqCst);
        self.handles().insert(fh, Handle { ino, cell, write, last_end: AtomicU64::new(0) });
        Ok((fh, keep_cache))
    }

    pub(crate) fn handle_cell(&self, fh: u64) -> Result<(u64, Arc<Cell>, bool), Errno> {
        let handles = self.handles();
        let handle = handles.get(&fh).ok_or(Errno::EBADF)?;
        Ok((handle.ino, handle.cell.clone(), handle.write))
    }

    /// The chunks a read needs from the server (empty: answer from the file now).
    pub(crate) fn read_needs(&self, cell: &Cell, offset: u64, size: u32) -> bool {
        !cell.lock().missing_runs(offset, offset + size as u64).is_empty()
    }

    pub(crate) async fn read(self: &Arc<Self>, ino: u64, cell: Arc<Cell>, offset: u64, size: u32, sequential: bool) -> Result<Vec<u8>, Errno> {
        let path = self.tree().path(ino).unwrap_or_else(|| cell.lock().path.clone());
        let end = offset + size as u64;
        // A program that reads on gets what follows in the same request, and goes on as soon as
        // its own bytes are here. After a jump, or if another program loads other parts in
        // between, a read gets only what it needs.
        let wait = cell.wait_for(offset, end);
        let mut turn = wait.turn_to_load(!sequential).await;
        if turn.is_some() && sequential && !wait.failed() && wait.goes_on() {
            self.load_ahead(turn, ino, &cell, offset);
            turn = wait.turn_to_load(false).await;
        }
        if let Some(turn) = turn {
            // A load it waited for was the first try.
            let tries = if wait.failed() { 1 } else { 2 };
            self.load_range(turn, &cell, &path, offset, end, tries).await?;
        }
        if sequential {
            self.read_ahead(ino, &cell, offset + size as u64);
        }
        cell.read_at(offset, size).map_err(Errno::from)
    }

    /// Note a read of handle `fh`; true if it continues where the last one ended (a program
    /// reading the file through, not a type check reading a header).
    pub(crate) fn note_read(&self, fh: u64, offset: u64, size: u32) -> bool {
        let handles = self.handles();
        let Some(handle) = handles.get(&fh) else { return false };
        let last = handle.last_end.swap(offset + size as u64, Ordering::SeqCst);
        // Parallel reads of the kernel may come slightly out of order.
        offset > 0 && offset + CHUNK >= last && offset <= last + CHUNK
    }

    /// Load the next part of a file in the background when a read comes near the end of what
    /// is loaded (keeps a video or a copy streaming without waits).
    pub(crate) fn read_ahead(self: &Arc<Self>, ino: u64, cell: &Arc<Cell>, from: u64) {
        if !self.is_online() || cell.lock().missing_runs(from, from + READ_AHEAD).is_empty() {
            return;
        }
        // One loader per file: if one runs, it is already ahead.
        self.load_ahead(None, ino, cell, from);
    }

    fn load_ahead(self: &Arc<Self>, turn: Option<OwnedMutexGuard<()>>, ino: u64, cell: &Arc<Cell>, from: u64) {
        let (drive, loaded) = (self.clone(), cell.clone());
        cell.load_ahead(&self.rt, turn, (from, from + READ_AHEAD), |turn| async move {
            let path = drive.tree().path(ino).unwrap_or_else(|| loaded.lock().path.clone());
            // One try: a read that waits for it, or the next one, tries again.
            let _ = drive.load_range(turn, &loaded, &path, from, from + READ_AHEAD, 1).await;
        });
    }

    fn download_url_cached(&self, key: &str) -> Option<String> {
        let urls = self.urls.lock().unwrap_or_else(|e| e.into_inner());
        urls.get(key).filter(|(_, until)| Instant::now() < *until).map(|(url, _)| url.clone())
    }

    async fn download_url(self: &Arc<Self>, key: &str, path: &str, version: &str) -> Result<String, Errno> {
        if let Some(url) = self.download_url_cached(key) {
            return Ok(url);
        }
        let mut request = FileURLService::default();
        request.uris.push(self.uri_of(path)?);
        if !version.is_empty() {
            request.entity = Some(version.to_string());
        }
        let answer = tokio::time::timeout(STALL, self.client.get_file_url(&request))
            .await
            .map_err(|_| {
                self.note_failure(Errno::ENETUNREACH);
                Errno::EIO
            })?
            .map_err(|e| {
                // The file is not what the listing says.
                if e.is_not_found() {
                    self.changed_at(path);
                }
                self.api_failed(&e)
            })?;
        let url = answer.urls.first().map(|u| u.url.clone()).ok_or(Errno::EIO)?;
        let until = chrono::DateTime::parse_from_rfc3339(&answer.expires)
            .ok()
            .and_then(|t| (t.with_timezone(&chrono::Utc) - chrono::Utc::now()).to_std().ok())
            .map(|left| Instant::now() + left.saturating_sub(Duration::from_secs(30)))
            .unwrap_or_else(|| Instant::now() + Duration::from_secs(300));
        self.urls
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .insert(key.to_string(), (url.clone(), until));
        Ok(url)
    }

    /// Load the missing chunks of bytes `start..end` of `cell` from the server version it
    /// belongs to.
    pub(crate) async fn ensure_range(self: &Arc<Self>, cell: &Arc<Cell>, path: &str, start: u64, end: u64) -> Result<(), Errno> {
        match cell.wait_for(start, end).turn_to_load(false).await {
            Some(turn) => self.load_range(turn, cell, path, start, end, 2).await,
            None => Ok(()),
        }
    }

    #[allow(clippy::too_many_arguments)]
    async fn load_range(
        self: &Arc<Self>,
        _turn: OwnedMutexGuard<()>,
        cell: &Arc<Cell>,
        path: &str,
        start: u64,
        end: u64,
        tries: u32,
    ) -> Result<(), Errno> {
        cell.loads_to(end);
        let (runs, key, version, remote_len, dropped) = {
            let state = cell.lock();
            (state.missing_runs(start, end), state.key.clone(), state.version.clone(), state.remote_len, state.dropped)
        };
        if runs.is_empty() {
            return Ok(());
        }
        if dropped {
            return Err(Errno::EIO);
        }
        if !self.is_online() {
            return Err(Errno::ENETUNREACH);
        }
        let needed: u64 = runs.iter().map(|(a, b)| (b - a) * CHUNK).sum();
        super::make_room(needed)?;
        if super::free_space(&self.info.data_dir) < DISK_RESERVE + needed {
            return Err(Errno::ENOSPC);
        }
        let _slot = self.fetch_slots.acquire().await.map_err(|_| Errno::EIO)?;
        for (first, last) in runs {
            let from = first * CHUNK;
            let to = (last * CHUNK).min(remote_len);
            let mut result = Err(Errno::EIO);
            for _ in 0..tries {
                result = self.fetch_range(cell, &key, path, &version, from, to, remote_len).await;
                if result.is_ok() {
                    break;
                }
                // Maybe an expired link: the next try gets a new one.
                self.urls.lock().unwrap_or_else(|e| e.into_inner()).remove(&key);
                if !self.is_online() || cell.lock().dropped {
                    break;
                }
            }
            if result.is_err() {
                self.save_cell(cell);
                cell.load_failed(from, to);
            }
            result?;
        }
        self.save_cell(cell);
        Ok(())
    }

    #[allow(clippy::too_many_arguments)]
    async fn fetch_range(
        self: &Arc<Self>,
        cell: &Arc<Cell>,
        key: &str,
        path: &str,
        version: &str,
        from: u64,
        to: u64,
        total: u64,
    ) -> Result<(), Errno> {
        use futures::StreamExt;
        let url = self.download_url(key, path, version).await?;
        let request = self.http.get(&url).header("Range", format!("bytes={}-{}", from, to - 1));
        let response = match tokio::time::timeout(STALL, request.send()).await {
            Ok(Ok(response)) => response,
            Ok(Err(e)) => {
                tracing::warn!(target: "vfs", error = %e, "Download failed");
                self.note_failure(Errno::ENETUNREACH);
                return Err(Errno::ENETUNREACH);
            }
            Err(_) => return Err(Errno::EIO),
        };
        let status = response.status().as_u16();
        let header = response
            .headers()
            .get("content-range")
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .to_string();
        let whole = status == 200 && from == 0 && to == total;
        // The server's file is longer than what is still needed of it once it was cut here.
        let longest = if cell.lock().changed { u64::MAX } else { total };
        if !(status == 206 && content_range_matches(&header, from, to - 1, total..=longest)) && !whole {
            tracing::warn!(target: "vfs", status, header = %header, "Unexpected answer to a range request");
            return Err(Errno::EIO);
        }
        let mut stream = response.bytes_stream();
        let mut offset = from;
        let mut pending: Vec<u8> = Vec::with_capacity(CHUNK as usize);
        loop {
            let next = tokio::time::timeout(STALL, stream.next()).await.map_err(|_| Errno::EIO)?;
            let Some(piece) = next else { break };
            let piece = piece.map_err(|_| Errno::EIO)?;
            pending.extend_from_slice(&piece);
            // Whole chunks are written as they arrive (each only if still missing).
            while pending.len() as u64 >= CHUNK || (offset + pending.len() as u64 >= to && !pending.is_empty()) {
                let take = (CHUNK as usize).min(pending.len()).min((to - offset) as usize);
                if take == 0 {
                    break;
                }
                let rest = pending.split_off(take);
                self.store_chunk(cell, offset, &pending)?;
                offset += take as u64;
                pending = rest;
            }
            if offset >= to {
                break;
            }
        }
        if offset != to {
            tracing::warn!(target: "vfs", got = offset - from, wanted = to - from, "A download ended early");
            return Err(Errno::EIO);
        }
        Ok(())
    }

    /// Write one chunk loaded from the server, unless a local write filled it meanwhile.
    fn store_chunk(&self, cell: &Cell, offset: u64, data: &[u8]) -> Result<(), Errno> {
        use std::os::unix::fs::FileExt;
        let chunk = offset / CHUNK;
        let mut state = cell.lock();
        if state.chunks.get(chunk) || offset >= state.remote_len {
            return Ok(());
        }
        if state.dropped {
            // The read would get zeros in its place.
            return Err(Errno::EIO);
        }
        let len = (data.len() as u64).min(state.remote_len - offset) as usize;
        cell.file.write_all_at(&data[..len], offset).map_err(Errno::from)?;
        state.chunks.set(chunk);
        state.map_changes += 1;
        drop(state);
        cell.arrived.notify_waiters();
        Ok(())
    }

    /// Remove the cached copy `key` if nothing uses it. Returns the bytes freed. Its record goes
    /// first: a file without a record is only loaded again, but a record without its file would
    /// count the chunks of a new empty copy as loaded.
    pub(crate) fn evict(&self, key: &str) -> Option<u64> {
        {
            // The record of a local change is all that brings it back.
            let cell = self.contents.get(key)?;
            let state = cell.lock();
            if state.open > 0 || state.changed {
                return None;
            }
        }
        let _ = self.store.delete_content(key);
        let freed = self.contents.evict(key);
        if freed.is_some() {
            // A close may have recorded it meanwhile. Or the disk was full: now there is space.
            if let Err(e) = self.store.delete_content(key) {
                tracing::warn!(target: "vfs", error = %e, "Failed to remove the record of a cached file");
            }
        } else if let Some(cell) = self.contents.get(key) {
            // In use again.
            self.save_row(&cell);
        }
        freed
    }

    /// Save a cell's chunk map (also when a load stopped half way), serialized with the other
    /// records of the drive.
    pub(crate) fn save_cell(&self, cell: &Cell) {
        let _one = self.persist_lock.lock().unwrap_or_else(|e| e.into_inner());
        let (row, count) = {
            let state = cell.lock();
            if state.dropped || state.map_changes == state.saved_map {
                return;
            }
            (state.row(), state.map_changes)
        };
        if !cell.on_disk() {
            return;
        }
        // Held while the row is written: who evicts or renames the cell removes the row after.
        let mut state = cell.lock();
        if state.dropped || state.key != row.key {
            return;
        }
        match self.store.save_content(&row) {
            Ok(()) => state.saved_map = state.saved_map.max(count),
            Err(e) => tracing::warn!(target: "vfs", error = %e, "Failed to record cached chunks"),
        }
    }
}
