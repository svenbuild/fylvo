use super::*;

impl Drive {
    pub(super) fn check_writable(&self) -> Result<(), Errno> {
        if self.stopping.load(Ordering::SeqCst) {
            return Err(Errno::EIO);
        }
        if self.read_only.load(Ordering::SeqCst) {
            return Err(Errno::EROFS);
        }
        Ok(())
    }

    // ---------------------------------------------------------------- server tree changes

    fn check_online(&self) -> Result<(), Errno> {
        if self.is_online() { Ok(()) } else { Err(Errno::ENETUNREACH) }
    }

    /// The server's file at `path` must still be the one the tree knows (else someone replaced
    /// it meanwhile; the folder is listed again).
    async fn check_same(self: &Arc<Self>, path: &str, remote: &Remote) -> Result<String, Errno> {
        let uri = self.uri_of(path)?;
        let info = self
            .client
            .get_file_info(&GetFileInfoService { uri: Some(uri.clone()), id: None, extended: None, folder_summary: None })
            .await
            .map_err(|e| {
                let errno = self.api_failed(&e);
                if errno == Errno::ENOENT {
                    self.changed_at(path);
                }
                errno
            })?;
        if info.id != remote.id {
            tracing::info!(target: "vfs", path = %path, "The server has another file at this path now");
            self.changed_at(path);
            return Err(Errno::ENOENT);
        }
        Ok(uri)
    }

    /// The file at `path` went to the trash for a rename that then did not happen: exactly that
    /// file comes back. In a shared folder it is in the owner's trash and stays there.
    async fn put_back(self: &Arc<Self>, path: &str, remote: &Remote) {
        if !self.info.remote_base.starts_with("cloudreve://my") || remote.id.is_empty() {
            return;
        }
        let by_id = GetFileInfoService { uri: None, id: Some(remote.id.clone()), extended: None, folder_summary: None };
        let restored = match self.client.get_file_info(&by_id).await {
            Ok(info) if info.path.starts_with("cloudreve://trash") => {
                let ids = remote.ids(&info.path);
                self.client.restore_files(&DeleteFileService { ids, uris: vec![info.path], unlink: None, skip_soft_delete: None }).await
            }
            // Someone else restored it already.
            Ok(_) => Ok(()),
            Err(e) => Err(e),
        };
        if let Err(e) = restored {
            tracing::warn!(target: "vfs", path = %path, error = %e, "A replaced file could not be restored from the trash");
            crate::utils::toast::send_warning_toast(&t!("vfsNotRestoredTitle"), &t!("vfsNotRestoredMessage", "name" => path));
        }
        self.changed_at(path);
    }

    /// Wait (up to `limit`) until no upload of `ino` or a node below it runs.
    async fn wait_for_upload(&self, ino: u64, limit: Duration) -> Result<(), Errno> {
        let until = Instant::now() + limit;
        loop {
            let uploading = {
                let tree = self.tree();
                tree.subtree(ino).iter().any(|n| tree.nodes.get(n).is_some_and(|n| n.uploading))
            };
            if !uploading {
                return Ok(());
            }
            if Instant::now() > until {
                return Err(Errno::EBUSY);
            }
            tokio::time::sleep(Duration::from_millis(200)).await;
        }
    }

    pub(crate) async fn mkdir(self: &Arc<Self>, parent: u64, name: &str, expired: impl Fn() -> bool) -> Result<FileAttr, Errno> {
        self.check_writable()?;
        if parent == ROOT && names::is_trash_name(name) {
            return Err(Errno::EPERM);
        }
        self.ensure_listing(parent, false).await?;
        self.check_online()?;
        let path = {
            let tree = self.tree();
            if tree.child(parent, name).is_some() {
                return Err(Errno::EEXIST);
            }
            names::join(&tree.path(parent).ok_or(Errno::ENOENT)?, name)
        };
        if expired() {
            return Err(Errno::EIO);
        }
        let uri = self.uri_of(&path)?;
        let file = self
            .client
            .create_file(&CreateFileService { uri, file_type: "folder".into(), err_on_conflict: Some(true), metadata: None })
            .await
            .map_err(|e| {
                // The answer can be lost: the server does not tell this drive what it did itself.
                self.changed_at(&path);
                self.api_failed(&e)
            })?;
        let ino = {
            let mut tree = self.tree();
            let mut node = Node::new(parent, name, true);
            node.remote = Some(Remote { id: file.id.clone(), version: String::new() });
            node.mtime = parse_time(&file.updated_at);
            node.listing = Some(Listing {
                // An event about it can have come before the answer: asked for at the next look.
                fresh_at: None,
                children: BTreeMap::new(),
                complete: true,
            });
            tree.add(parent, node)
        };
        self.getattr(ino)
    }

    pub(crate) async fn unlink(self: &Arc<Self>, parent: u64, name: &str, dir: bool, expired: impl Fn() -> bool) -> Result<(), Errno> {
        self.check_writable()?;
        self.ensure_listing(parent, false).await?;
        let ino = self.tree().child(parent, name).ok_or(Errno::ENOENT)?;
        // No new upload of it from here; a running one is waited for.
        let _busy = Busy::new(self, &[ino]);
        self.wait_for_upload(ino, Duration::from_secs(15)).await?;
        let (path, remote, is_dir) = {
            let tree = self.tree();
            let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
            (tree.path(ino).ok_or(Errno::ENOENT)?, node.remote.clone(), node.is_dir)
        };
        if dir != is_dir {
            return Err(if dir { Errno::ENOTDIR } else { Errno::EISDIR });
        }
        if is_dir {
            // The server's current content counts, not an old listing (the server would trash
            // a folder that someone filled meanwhile).
            if remote.is_some() {
                self.check_online()?;
                self.refresh_now(ino).await?;
            } else {
                self.ensure_listing(ino, false).await?;
            }
            let empty = self.tree().nodes.get(&ino).and_then(|n| n.listing.as_ref()).is_some_and(|l| l.children.is_empty());
            if !empty {
                return Err(Errno::ENOTEMPTY);
            }
        }
        if let Some(remote) = &remote {
            self.check_online()?;
            let uri = self.check_same(&path, remote).await?;
            if expired() {
                return Err(Errno::EIO);
            }
            if let Err(e) = self
                .client
                .delete_files(&DeleteFileService { ids: remote.ids(&uri), uris: vec![uri], unlink: None, skip_soft_delete: None })
                .await
            {
                self.changed_at(&path);
                return Err(self.api_failed(&e));
            }
        }
        let change = {
            let mut tree = self.tree();
            tree.detach(ino);
            tree.nodes.get_mut(&ino).and_then(|n| n.change.take())
        };
        if let Some(change) = change {
            let _ = self.store.delete_change(&path);
            self.contents.remove(&change.cell);
            let _ = self.store.delete_content(&change.cell.key());
        }
        let _ = self.store.forget_tree(&path);
        self.mark_stale(names::parent_of(&path));
        Ok(())
    }

    pub(crate) async fn rename(
        self: &Arc<Self>,
        parent: u64,
        name: &str,
        new_parent: u64,
        new_name: &str,
        no_replace: bool,
        expired: impl Fn() -> bool,
    ) -> Result<(), Errno> {
        match self.rename_once(parent, name, new_parent, new_name, no_replace, &expired, true).await {
            // The server has a file of that name the drive did not know yet: the folder is
            // listed again and the rename tried once more (now as a replace).
            Err(e) if e == RETRY_RENAME => {
                self.refresh_now(new_parent).await?;
                self.rename_once(parent, name, new_parent, new_name, no_replace, &expired, false).await
            }
            result => result,
        }
    }

    #[allow(clippy::too_many_arguments)]
    async fn rename_once(
        self: &Arc<Self>,
        parent: u64,
        name: &str,
        new_parent: u64,
        new_name: &str,
        no_replace: bool,
        expired: &impl Fn() -> bool,
        may_retry: bool,
    ) -> Result<(), Errno> {
        self.check_writable()?;
        if new_parent == ROOT && names::is_trash_name(new_name) {
            return Err(Errno::EPERM);
        }
        self.ensure_listing(parent, false).await?;
        self.ensure_listing(new_parent, false).await?;
        let ino = self.tree().child(parent, name).ok_or(Errno::ENOENT)?;
        let target = self.tree().child(new_parent, new_name).filter(|t| *t != ino);
        // No new upload of the source, the target or anything below them from here; running
        // ones are waited for (also below a folder: they still go to the old path).
        let _busy = Busy::new(self, &[Some(ino), target].into_iter().flatten().collect::<Vec<_>>());
        self.wait_for_upload(ino, Duration::from_secs(15)).await?;
        let (old_path, new_path, remote, is_dir, target) = {
            let tree = self.tree();
            let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
            let target = tree.child(new_parent, new_name).filter(|t| *t != ino);
            (
                tree.path(ino).ok_or(Errno::ENOENT)?,
                names::join(&tree.path(new_parent).ok_or(Errno::ENOENT)?, new_name),
                node.remote.clone(),
                node.is_dir,
                target,
            )
        };
        if old_path == new_path {
            return Ok(());
        }
        // A save right after the last one: the file it replaces may still be uploading.
        if let Some(target) = target {
            self.wait_for_upload(target, Duration::from_secs(15)).await?;
        }
        if is_dir && names::is_below(&new_path, &old_path) {
            return Err(Errno::EINVAL);
        }
        if remote.is_none() {
            // Case 1: only here so far (new file, temp name, or a folder that only holds
            // changes): a local rename. Over a server file it gives that file new content.
            return self.rename_local(ino, new_parent, new_name, &old_path, &new_path, target, no_replace);
        }
        // Case 3: onto an existing file ("move and replace"): only file over file.
        let replaced = match target {
            Some(_) if no_replace => return Err(Errno::EEXIST),
            Some(target) => {
                let tree = self.tree();
                let target_node = tree.nodes.get(&target).ok_or(Errno::ENOENT)?;
                match (is_dir, target_node.is_dir) {
                    (false, false) => Some((target, target_node.remote.clone())),
                    (true, true) => return Err(Errno::EEXIST),
                    (true, false) => return Err(Errno::ENOTDIR),
                    (false, true) => return Err(Errno::EISDIR),
                }
            }
            None => None,
        };
        // Case 2: on the server first.
        self.check_online()?;
        let same_folder = parent == new_parent;
        if !same_folder && name != new_name {
            return Err(Errno::EXDEV);
        }
        let remote = remote.expect("checked");
        let target_remote = replaced.as_ref().and_then(|(_, target_remote)| target_remote.as_ref());
        let target_uri = match target_remote {
            Some(target_remote) => Some(self.check_same(&new_path, target_remote).await?),
            None => None,
        };
        // Last, so that little can happen to the file between this check and its rename.
        let uri = self.check_same(&old_path, &remote).await?;
        // The file replaced goes to the server's trash first (the server cannot rename over a
        // file). If the rename fails afterwards, it can be restored from there.
        if let (Some(target_remote), Some(target_uri)) = (target_remote, target_uri) {
            if expired() {
                return Err(Errno::EIO);
            }
            if let Err(e) = self
                .client
                .delete_files(&DeleteFileService { ids: target_remote.ids(&target_uri), uris: vec![target_uri], unlink: None, skip_soft_delete: None })
                .await
            {
                self.changed_at(&new_path);
                return Err(self.api_failed(&e));
            }
        }
        if expired() {
            if let Some(target_remote) = target_remote {
                self.changed_at(&new_path);
                self.put_back(&new_path, target_remote).await;
            }
            return Err(Errno::EIO);
        }
        let result = if same_folder {
            self.client
                .rename_file(&RenameFileService { uri: uri.clone(), new_name: new_name.to_string(), ids: remote.ids(&uri) })
                .await
                .map(|_| ())
        } else {
            let dst = self.uri_of(names::parent_of(&new_path))?;
            self.client
                .move_files(&MoveFileService { uris: vec![uri.clone()], dst, copy: None, ids: remote.ids(&uri) })
                .await
        };
        if let Err(e) = result {
            // Unknown outcome after a lost answer: both folders are listed again.
            self.changed_at(&old_path);
            self.changed_at(&new_path);
            let errno = self.api_failed(&e);
            if let (Some(target_remote), true) = (target_remote, e.is_other_file()) {
                self.put_back(&new_path, target_remote).await;
            }
            if errno == Errno::EEXIST && may_retry && replaced.is_none() && !no_replace {
                return Err(RETRY_RENAME);
            }
            return Err(errno);
        }
        {
            // Under the record lock: no change below is recorded with the old path afterwards.
            let _one = self.persist_lock.lock().unwrap_or_else(|e| e.into_inner());
            if let Some((target, _)) = &replaced {
                // The replaced file and any local change of it go.
                let change = {
                    let mut tree = self.tree();
                    tree.detach(*target);
                    tree.nodes.get_mut(target).and_then(|n| n.change.take())
                };
                if let Some(change) = change {
                    let key = change.cell.key();
                    let _ = self.store.delete_change_of(&new_path, &key);
                    self.contents.remove(&change.cell);
                    let _ = self.store.delete_content(&key);
                }
            }
            {
                let mut tree = self.tree();
                tree.move_to(ino, new_parent, new_name);
                for below in tree.subtree(ino) {
                    if let (Some(path), Some(change)) = (tree.path(below), tree.nodes.get(&below).and_then(|n| n.change.as_ref())) {
                        change.cell.lock().path = path;
                    }
                }
            }
            if let Err(e) = self.store.move_changes(&old_path, &new_path) {
                tracing::error!(target: "vfs", error = %e, "Failed to record the new path of changes");
            }
        }
        let _ = self.store.forget_tree(&old_path);
        self.mark_stale(names::parent_of(&old_path));
        // Also what is below: an event can have named it by its old path.
        self.changed_at(&new_path);
        if self.is_pinned(&new_path) && !self.is_pinned(&old_path) {
            self.pin_wake.notify_one();
        }
        Ok(())
    }

    #[allow(clippy::too_many_arguments)]
    fn rename_local(
        &self,
        ino: u64,
        new_parent: u64,
        new_name: &str,
        old_path: &str,
        new_path: &str,
        target: Option<u64>,
        no_replace: bool,
    ) -> Result<(), Errno> {
        let mut dropped = None;
        let is_dir;
        // Under the record lock: the tree, the row picture and its transaction belong together.
        let one = self.persist_lock.lock().unwrap_or_else(|e| e.into_inner());
        {
            let mut tree = self.tree();
            is_dir = tree.nodes.get(&ino).is_some_and(|n| n.is_dir);
            if let Some(target) = target {
                if no_replace {
                    return Err(Errno::EEXIST);
                }
                let target_node = tree.nodes.get(&target).ok_or(Errno::ENOENT)?;
                if target_node.is_dir || is_dir {
                    return Err(if is_dir { Errno::EEXIST } else { Errno::EISDIR });
                }
                if target_node.uploading {
                    return Err(Errno::EBUSY);
                }
                // The kernel now shows this node under the target name: it takes the target's
                // server identity, the old target node goes.
                let target_remote = target_node.remote.clone();
                tree.detach(target);
                if let Some(old) = tree.nodes.get_mut(&target).and_then(|n| n.change.take()) {
                    dropped = Some(old.cell);
                }
                if let Some(node) = tree.nodes.get_mut(&ino) {
                    node.remote = target_remote;
                }
            }
            tree.move_to(ino, new_parent, new_name);
            if let Some(change) = tree.nodes.get_mut(&ino).and_then(|n| n.change.as_mut()) {
                change.local_only = names::is_local_only(new_name);
            }
            for below in tree.subtree(ino) {
                if let (Some(path), Some(change)) = (tree.path(below), tree.nodes.get(&below).and_then(|n| n.change.as_ref())) {
                    change.cell.lock().path = path;
                }
            }
        }
        // One transaction: a crash never leaves a change without its row.
        let row = {
            let tree = self.tree();
            tree.nodes.get(&ino).and_then(|node| node.change.as_ref().map(|c| (Self::change_row(new_path, node, c), c.cell.lock().row())))
        };
        let result = if is_dir {
            self.store.move_changes(old_path, new_path)
        } else {
            self.store.replace_change(&[old_path, new_path], row.as_ref().map(|(r, c)| (r, c)))
        };
        drop(one);
        if let Err(e) = result {
            tracing::error!(target: "vfs", error = %e, "Failed to record a rename");
            return Err(Errno::EIO);
        }
        if let Some(cell) = dropped {
            self.contents.remove(&cell);
            let _ = self.store.delete_content(&cell.key());
        }
        if !is_dir {
            self.schedule_upload(ino);
        }
        Ok(())
    }
}

/// Marks nodes busy (no upload starts for them or below them) until dropped.
pub(crate) struct Busy<'a> {
    drive: &'a Drive,
    inos: Vec<u64>,
}

impl<'a> Busy<'a> {
    pub(crate) fn new(drive: &'a Drive, inos: &[u64]) -> Self {
        let mut tree = drive.tree();
        for ino in inos {
            if let Some(node) = tree.nodes.get_mut(ino) {
                node.busy += 1;
            }
        }
        Self { drive, inos: inos.to_vec() }
    }
}

impl Drop for Busy<'_> {
    fn drop(&mut self) {
        let mut tree = self.drive.tree();
        for ino in &self.inos {
            if let Some(node) = tree.nodes.get_mut(ino) {
                node.busy = node.busy.saturating_sub(1);
            }
        }
    }
}

/// A rename met a name on the server the drive did not know (listed again, tried once more).
const RETRY_RENAME: Errno = Errno::EAGAIN;
