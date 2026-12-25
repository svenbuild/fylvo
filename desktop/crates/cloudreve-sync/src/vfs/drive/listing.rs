use super::*;

impl Drive {
    // ---------------------------------------------------------------- listings

    /// Whether a listing of folder `ino` need not be asked for again yet. The top folder also
    /// tells whether the drive is read-only, no event does.
    fn is_fresh(&self, ino: u64, listing: &Listing) -> bool {
        let limit = if ino != ROOT && self.hears_events() { FRESH_WITH_EVENTS } else { FRESH };
        listing.fresh_at.is_some_and(|at| at.elapsed() < limit)
    }

    /// Whether a name that is not in this listing may still be on the server: also with events
    /// that is asked for after a minute (a rename onto such a name would replace the file).
    fn may_miss_names(listing: &Listing) -> bool {
        listing.fresh_at.is_none_or(|at| at.elapsed() >= FRESH)
    }

    /// Make sure folder `ino` has a listing: the one in memory, else the stored one (both
    /// refreshed in the background when old), else from the server. Scanners get no folder
    /// that was never listed.
    pub(crate) async fn ensure_listing(self: &Arc<Self>, ino: u64, scanner: bool) -> Result<(), Errno> {
        let (state, path) = {
            let tree = self.tree();
            let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
            if !node.is_dir {
                return Err(Errno::ENOTDIR);
            }
            let state = node.listing.as_ref().map(|l| (l.complete, self.is_fresh(ino, l)));
            (state, tree.path(ino).ok_or(Errno::ENOENT)?)
        };
        match state {
            Some((true, true)) => return Ok(()),
            Some((true, false)) => {
                self.refresh_in_background(ino);
                return Ok(());
            }
            // Made up at start: what is known is all there is offline (or for a scanner).
            Some((false, _)) if scanner || !self.is_online() => return Ok(()),
            Some((false, _)) => return self.refresh(ino).await,
            None => {}
        }
        if self.load_stored_listing(ino, &path) {
            self.refresh_in_background(ino);
            return Ok(());
        }
        if scanner {
            return Err(Errno::EACCES);
        }
        if !self.is_online() {
            return Err(Errno::ENETUNREACH);
        }
        self.refresh(ino).await
    }

    /// Take the stored listing of a folder that has none in memory (no server request).
    pub(crate) fn load_stored_listing(&self, ino: u64, path: &str) -> bool {
        match self.store.load_listing(path) {
            Ok(Some(rows)) => {
                let files: Vec<Listed> = rows.into_iter().map(Listed::from_row).collect();
                self.apply_listing(ino, files, None, None);
                true
            }
            _ => false,
        }
    }

    fn refresh_in_background(self: &Arc<Self>, ino: u64) {
        if !self.is_online() || !self.refreshing.lock().unwrap_or_else(|e| e.into_inner()).insert(ino) {
            return;
        }
        let drive = self.clone();
        self.rt.spawn(async move {
            // One that came too late is asked for again at the next access.
            if drive.list_for_later(ino).await.is_ok() {
                drive.prefetch_children(ino);
            }
            drive.refreshing.lock().unwrap_or_else(|e| e.into_inner()).remove(&ino);
        });
    }

    /// List a folder that was shown before again, unless that happened since it changed. True if
    /// something changed before the listing came: it was not applied.
    pub(crate) async fn reload(self: &Arc<Self>, ino: u64) -> bool {
        let (path, listed, fresh) = {
            let tree = self.tree();
            let listing = tree.nodes.get(&ino).and_then(|n| n.listing.as_ref());
            (tree.path(ino), listing.is_some(), listing.is_some_and(|l| l.fresh_at.is_some()))
        };
        let Some(path) = path else { return false };
        !fresh
            && self.is_online()
            && (listed || self.load_stored_listing(ino, &path))
            && self.list(ino, false).await == Ok(false)
    }

    /// List a folder on the server now (without the subfolders), unless that happened in the
    /// last two seconds.
    pub(crate) async fn refresh_now(self: &Arc<Self>, ino: u64) -> Result<(), Errno> {
        self.refresh_one(ino, true).await
    }

    fn list_lock(&self, ino: u64) -> Arc<tokio::sync::Mutex<()>> {
        self.list_locks
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .entry(ino)
            .or_default()
            .clone()
    }

    /// List folder `ino` on the server (one request per folder at a time), then its subfolders
    /// in the background, so opening one of them is instant.
    pub(crate) async fn refresh(self: &Arc<Self>, ino: u64) -> Result<(), Errno> {
        self.refresh_one(ino, false).await?;
        self.prefetch_children(ino);
        Ok(())
    }

    /// List up to 16 subfolders of `ino` that were never listed (bounded by the request slots).
    fn prefetch_children(self: &Arc<Self>, ino: u64) {
        const PREFETCH: usize = 16;
        let children: Vec<u64> = {
            let tree = self.tree();
            let Some(listing) = tree.nodes.get(&ino).and_then(|n| n.listing.as_ref()) else { return };
            listing
                .children
                .values()
                .filter(|child| tree.nodes.get(child).is_some_and(|n| n.is_dir && n.listing.is_none()))
                .take(PREFETCH)
                .copied()
                .collect()
        };
        for child in children {
            let drive = self.clone();
            self.rt.spawn(async move {
                let path = drive.tree().path(child);
                let Some(path) = path else { return };
                if !drive.load_stored_listing(child, &path) {
                    let _ = drive.list_for_later(child).await;
                }
            });
        }
    }

    async fn refresh_one(self: &Arc<Self>, ino: u64, force: bool) -> Result<(), Errno> {
        for _ in 0..3 {
            if self.list(ino, force).await? {
                return Ok(());
            }
        }
        // Who needs the current state (a deletion) must not take an older one for it.
        if force { Err(Errno::EBUSY) } else { Ok(()) }
    }

    /// The same for a listing no program waits for. One the server never answers gives its place
    /// back, the folder is asked for again at the next access.
    async fn list_for_later(self: &Arc<Self>, ino: u64) -> Result<bool, Errno> {
        const LIMIT: Duration = Duration::from_secs(120);
        let _turn = self.background_slots.acquire().await.map_err(|_| Errno::EIO)?;
        tokio::time::timeout(LIMIT, self.list(ino, false)).await.unwrap_or(Err(Errno::EIO))
    }

    /// Ask the server for a listing. False if something changed before it came: not applied.
    async fn list(self: &Arc<Self>, ino: u64, force: bool) -> Result<bool, Errno> {
        let asked = BootTime::now();
        let lock = self.list_lock(ino);
        let _one = lock.lock().await;
        let (path, generation) = {
            let tree = self.tree();
            let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
            let fresh_at = node.listing.as_ref().and_then(|l| l.fresh_at);
            // Forced: only a listing asked after this call counts; else one younger than 2 s.
            let recent = match fresh_at {
                Some(at) if force => at > asked,
                Some(at) => at.elapsed() < Duration::from_secs(2),
                None => false,
            };
            if recent {
                return Ok(true);
            }
            (tree.path(ino).ok_or(Errno::ENOENT)?, node.generation)
        };
        let uri = self.uri_of(&path)?;
        let _slot = self.meta_slots.acquire().await.map_err(|_| Errno::EIO)?;
        // A listing counts from when it was asked for (a forced refresh never takes one that
        // was asked before it).
        let sent = BootTime::now();
        let mut files = Vec::new();
        let mut previous = None;
        let mut capability = None;
        let mut id = None;
        loop {
            let page = match self.client.list_files_all(previous.as_ref(), &uri, 1000).await {
                Ok(page) => page,
                Err(e) => {
                    let errno = self.api_failed(&e);
                    if errno == Errno::ENOENT {
                        self.mark_parent_stale(ino);
                    }
                    return Err(errno);
                }
            };
            if capability.is_none() {
                capability = page.res.props.capability.clone();
            }
            if id.is_none() {
                id = page.res.parent.as_ref().map(|folder| folder.id.clone()).filter(|id| !id.is_empty());
            }
            files.extend(page.res.files.iter().map(Listed::from_response));
            let more = page.more;
            previous = Some(page);
            if !more {
                break;
            }
        }
        if ino == ROOT {
            if let Some(read_only) = crate::drive::guard::is_read_only_capability(capability.as_deref()) {
                self.read_only.store(read_only, Ordering::SeqCst);
            }
        }
        let mut rows: Vec<EntryRow> = files.iter().map(Listed::to_row).collect();
        let applied = self.apply_listing(ino, files, Some(sent), Some(generation));
        if let Some(id) = id.filter(|_| ino == ROOT) {
            let before = self.top_id.lock().unwrap_or_else(|e| e.into_inner()).replace(id.clone());
            if before.is_some_and(|before| before != id) {
                tracing::info!(target: "vfs", "Another folder has the place of the top folder");
                self.mark_all_stale();
                *self.events_heard.lock().unwrap_or_else(|e| e.into_inner()) = None;
                self.top_replaced.notify_one();
            }
        }
        if !applied {
            tracing::debug!(target: "vfs", path = %path, "A listing came after a change, asked again later");
            return Ok(false);
        }
        // What was uploaded since it was asked for is stored as the tree has it.
        for node in self.tree().nodes.values().filter(|n| n.parent == ino && n.change.is_none() && n.settled.is_some() && n.is_ours(Some(sent))) {
            rows.retain(|row| row.name != node.name);
            rows.extend(Listed::from_node(node).map(|file| file.to_row()));
        }
        if let Err(e) = self.store.save_listing(&path, &rows, now_secs()) {
            tracing::warn!(target: "vfs", error = %e, "Failed to store a listing");
        }
        Ok(true)
    }

    fn mark_parent_stale(&self, ino: u64) {
        let mut tree = self.tree();
        let parent = tree.nodes.get(&ino).map(|n| n.parent).unwrap_or(0);
        if let Some(listing) = tree.nodes.get_mut(&parent).and_then(|n| n.listing.as_mut()) {
            listing.fresh_at = None;
        }
    }

    /// Mark the folder at `path` (and its parent) as old.
    pub(crate) fn mark_stale(&self, path: &str) {
        let mut tree = self.tree();
        for folder in [path, names::parent_of(path)] {
            if let Some(ino) = Self::find(&tree, folder) {
                if let Some(listing) = tree.nodes.get_mut(&ino).and_then(|n| n.listing.as_mut()) {
                    listing.fresh_at = None;
                }
            }
        }
    }

    /// Something at `path` changed on the server: the listings that show it are old, also those
    /// on their way here and those below it (another folder may have taken its place).
    pub(crate) fn changed_at(&self, path: &str) {
        let mut tree = self.tree();
        let mut folders = Self::find(&tree, path).map(|ino| tree.subtree(ino)).unwrap_or_default();
        folders.extend(Self::find(&tree, names::parent_of(path)));
        for ino in folders {
            tree.changed_in(ino);
            if let Some(listing) = tree.nodes.get_mut(&ino).and_then(|n| n.listing.as_mut()) {
                listing.fresh_at = None;
            }
        }
    }

    pub(crate) fn mark_all_stale(&self) {
        let mut tree = self.tree();
        for node in tree.nodes.values_mut() {
            node.generation += 1;
            if let Some(listing) = node.listing.as_mut() {
                listing.fresh_at = None;
            }
        }
    }

    /// The node at `path` among the folders the tree has listed.
    pub(crate) fn find(tree: &Tree, path: &str) -> Option<u64> {
        let mut ino = ROOT;
        if path.is_empty() {
            return Some(ino);
        }
        for part in path.split('/') {
            ino = tree.child(ino, part)?;
        }
        Some(ino)
    }

    /// Merge a server listing into the tree. Local changes and files being uploaded keep their
    /// own size and date and are never removed by a listing. `generation`: the folder's
    /// generation when the listing was asked for (`None`: a stored one, only for a folder
    /// without a listing). If something changed in between, nothing is applied and `false`
    /// returned; a folder without a listing takes it, but not as new.
    fn apply_listing(&self, ino: u64, files: Vec<Listed>, asked: Option<BootTime>, generation: Option<u64>) -> bool {
        let mut fresh_at = asked;
        let mut changed_versions = Vec::new();
        let mut tree = self.tree();
        // Listed by the server while the stored one was read.
        if asked.is_none() && tree.nodes.get(&ino).is_some_and(|n| n.listing.is_some()) {
            return false;
        }
        // Newer than an upload that ended meanwhile: which one counts shows the next listing.
        let newer = tree.nodes.get(&ino).and_then(|n| n.listing.as_ref()).is_some_and(|listing| {
            listing.children.iter().any(|(name, child)| {
                let row = || files.iter().find(|file| file.name == *name);
                tree.nodes.get(child).is_some_and(|node| node.is_outdated(asked, row))
            })
        });
        let old = match tree.nodes.get_mut(&ino) {
            Some(node) => {
                if newer || generation != Some(node.generation) {
                    fresh_at = None;
                    if let Some(listing) = node.listing.as_mut() {
                        listing.fresh_at = None;
                        return false;
                    }
                }
                node.listing.take().map(|l| l.children).unwrap_or_default()
            }
            None => return false,
        };
        // Folders that hold a local change or an upload (also deeper down) stay, even if the
        // server no longer has them: the upload makes them again.
        let mut holding = std::collections::HashSet::new();
        for (child_ino, node) in tree.nodes.iter() {
            if node.is_ours(asked) {
                let mut at = *child_ino;
                while let Some(n) = tree.nodes.get(&at) {
                    if !holding.insert(at) || at == ROOT || n.parent == 0 {
                        break;
                    }
                    at = n.parent;
                }
            }
        }
        let mut children = BTreeMap::new();
        for file in files {
            if names::is_trash_name(&file.name) && ino == ROOT {
                continue;
            }
            let same_kind = |child: &u64| tree.nodes.get(child).is_some_and(|n| n.is_dir == file.is_dir);
            // A folder in the place of a changed file (or the other way): the local change stays
            // in sight until its upload made a conflict copy of it.
            if let Some(child) = old.get(&file.name).filter(|child| holding.contains(child) && !same_kind(child)) {
                children.insert(file.name, *child);
                continue;
            }
            let existing = old.get(&file.name).copied().filter(same_kind);
            let remote = Remote { id: file.id.clone(), version: file.version.clone() };
            match existing {
                Some(child) => {
                    let node = tree.nodes.get_mut(&child).expect("child exists");
                    if !node.is_ours(asked) {
                        if !node.is_dir && node.remote.as_ref() != Some(&remote) {
                            changed_versions.push(child);
                        }
                        node.remote = Some(remote);
                        node.size = file.size;
                        node.mtime = file.mtime;
                    } else if node.remote.is_none() && node.is_dir {
                        node.remote = Some(remote);
                    }
                    children.insert(file.name, child);
                }
                None => {
                    let mut node = Node::new(ino, &file.name, file.is_dir);
                    node.remote = Some(remote);
                    node.size = file.size;
                    node.mtime = file.mtime;
                    let name = file.name.clone();
                    let new_ino = tree.next;
                    tree.next += 1;
                    tree.nodes.insert(new_ino, node);
                    children.insert(name, new_ino);
                }
            }
        }
        // Gone from the server: kept only while it holds a local change or uploads.
        for (name, child) in old {
            if children.get(&name) == Some(&child) {
                continue;
            }
            let keep = !children.contains_key(&name) && holding.contains(&child);
            if keep {
                children.insert(name, child);
            } else if let Some(node) = tree.nodes.get_mut(&child) {
                node.parent = 0;
            }
        }
        if let Some(node) = tree.nodes.get_mut(&ino) {
            node.listing = Some(Listing { fresh_at, children, complete: true });
        }
        drop(tree);
        for child in changed_versions {
            self.invalidate(child);
        }
        true
    }

    /// Make the nodes along `path` known (from the store or the server). Returns the node.
    pub(crate) async fn resolve(self: &Arc<Self>, path: &str) -> Result<u64, Errno> {
        let mut ino = ROOT;
        if path.is_empty() {
            return Ok(ino);
        }
        for part in path.split('/') {
            self.ensure_listing(ino, false).await?;
            ino = self.tree().child(ino, part).ok_or(Errno::ENOENT)?;
        }
        Ok(ino)
    }

    pub(crate) async fn lookup(self: &Arc<Self>, parent: u64, name: &str, scanner: bool) -> Result<FileAttr, Errno> {
        self.ensure_listing(parent, scanner).await?;
        // A name not in an old listing may be new on the server: asked before saying no.
        let missing_from_old = {
            let tree = self.tree();
            tree.child(parent, name).is_none()
                && tree
                    .nodes
                    .get(&parent)
                    .and_then(|n| n.listing.as_ref())
                    .is_some_and(Self::may_miss_names)
        };
        let mut missing = Errno::ENOENT;
        if missing_from_old && !scanner && self.is_online() {
            match self.refresh_one(parent, true).await {
                // No connection: what is known counts, as offline.
                Ok(()) | Err(Errno::ENETUNREACH) => {}
                // Not known whether it is there.
                Err(e) => missing = e,
            }
        }
        let tree = self.tree();
        let ino = tree.child(parent, name).ok_or(missing)?;
        let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
        if !self.visible(node) {
            return Err(Errno::ENOENT);
        }
        Ok(self.attr_of(ino, node))
    }

    /// A lookup answered from a listing in memory, `None` if the folder must be listed first.
    pub(crate) fn lookup_now(self: &Arc<Self>, parent: u64, name: &str) -> Option<Result<FileAttr, Errno>> {
        if !self.listed_now(parent) {
            return None;
        }
        let tree = self.tree();
        let answer = match tree.child(parent, name).and_then(|ino| Some((ino, tree.nodes.get(&ino)?))) {
            Some((ino, node)) if self.visible(node) => Ok(self.attr_of(ino, node)),
            Some(_) => Err(Errno::ENOENT),
            None => {
                // Not in an old listing: the slow way asks the server first (online).
                let old = tree
                    .nodes
                    .get(&parent)
                    .and_then(|n| n.listing.as_ref())
                    .is_some_and(Self::may_miss_names);
                if old && self.is_online() {
                    return None;
                }
                Err(Errno::ENOENT)
            }
        };
        Some(answer)
    }

    /// The entries of a folder listed in memory, `None` if it must be listed first.
    pub(crate) fn readdir_now(self: &Arc<Self>, ino: u64) -> Option<Vec<(u64, FileType, String)>> {
        if !self.listed_now(ino) {
            return None;
        }
        Some(self.entries(ino))
    }

    /// The entries of a folder with their attributes (`readdirplus`).
    pub(crate) fn entries_plus(&self, ino: u64) -> Vec<(String, FileAttr)> {
        let tree = self.tree();
        let Some(listing) = tree.nodes.get(&ino).and_then(|n| n.listing.as_ref()) else {
            return Vec::new();
        };
        listing
            .children
            .iter()
            .filter_map(|(name, child)| {
                let node = tree.nodes.get(child)?;
                self.visible(node).then(|| (name.clone(), self.attr_of(*child, node)))
            })
            .collect()
    }

    /// Whether folder `ino` has a listing in memory (old ones are refreshed in the background).
    pub(crate) fn listed_now(self: &Arc<Self>, ino: u64) -> bool {
        let stale = {
            let tree = self.tree();
            let Some(listing) = tree.nodes.get(&ino).and_then(|n| n.listing.as_ref()) else { return false };
            if !listing.complete {
                return false;
            }
            !self.is_fresh(ino, listing)
        };
        if stale {
            self.refresh_in_background(ino);
        }
        true
    }

    fn entries(&self, ino: u64) -> Vec<(u64, FileType, String)> {
        self.entries_plus(ino)
            .into_iter()
            .map(|(name, attr)| (attr.ino.0, attr.kind, name))
            .collect()
    }

    /// The entries of folder `ino` (without "." and "..").
    pub(crate) async fn readdir(self: &Arc<Self>, ino: u64, scanner: bool) -> Result<Vec<(u64, FileType, String)>, Errno> {
        self.ensure_listing(ino, scanner).await?;
        Ok(self.entries(ino))
    }
}

/// A file or folder as a listing names it.
pub(crate) struct Listed {
    pub name: String,
    pub is_dir: bool,
    pub size: u64,
    pub mtime: SystemTime,
    pub id: String,
    pub version: String,
    /// An upload of it was begun and nothing more.
    pub(super) unfinished: bool,
}

impl Listed {
    pub(crate) fn from_response(file: &FileResponse) -> Self {
        let is_dir = file.file_type == file_type::FOLDER;
        Self {
            name: file.name.clone(),
            is_dir,
            size: if is_dir { 0 } else { file.size.max(0) as u64 },
            mtime: parse_time(&file.updated_at),
            id: file.id.clone(),
            version: file.primary_entity.clone().unwrap_or_default(),
            unfinished: crate::tasks::upload::upload_unfinished(file),
        }
    }

    fn from_node(node: &Node) -> Option<Self> {
        let remote = node.remote.clone()?;
        Some(Self {
            name: node.name.clone(),
            is_dir: node.is_dir,
            size: node.size,
            mtime: node.mtime,
            id: remote.id,
            version: remote.version,
            unfinished: false,
        })
    }

    fn from_row(row: EntryRow) -> Self {
        Self {
            name: row.name,
            is_dir: row.is_dir != 0,
            size: row.size.max(0) as u64,
            mtime: from_unix(row.mtime),
            id: row.file_id,
            version: row.version,
            unfinished: false,
        }
    }

    fn to_row(&self) -> EntryRow {
        EntryRow {
            name: self.name.clone(),
            is_dir: self.is_dir as i32,
            size: self.size as i64,
            mtime: unix(self.mtime),
            file_id: self.id.clone(),
            version: self.version.clone(),
        }
    }
}
