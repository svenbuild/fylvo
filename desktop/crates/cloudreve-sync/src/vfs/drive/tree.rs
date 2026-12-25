use super::*;

#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Remote {
    pub id: String,
    /// The server version (`primary_entity`), "" for folders.
    pub version: String,
}

impl Remote {
    /// The `ids` of a request that means this file, at `uri`.
    pub(super) fn ids(&self, uri: &str) -> Option<HashMap<String, String>> {
        (!self.id.is_empty()).then(|| HashMap::from([(uri.to_string(), self.id.clone())]))
    }
}

/// A local change of a file not uploaded yet.
pub(crate) struct Change {
    pub cell: Arc<Cell>,
    /// A temp name of an editor: kept here, never uploaded.
    pub local_only: bool,
    /// When the upload may start (`None` while open for writing).
    pub due: Option<Instant>,
    pub failed: Option<String>,
    pub attempts: u32,
    /// Found "changed and open" after a crash: uploaded as a conflict copy, never over the
    /// server file.
    pub recovered: bool,
    /// Saved as a conflict copy at this write count while a program had the file open.
    pub copied: Option<u64>,
}

pub(crate) struct Listing {
    /// When the server last listed it (`None`: from the store, stale).
    pub fresh_at: Option<BootTime>,
    pub children: BTreeMap<String, u64>,
    /// False for a folder made up at start to hold a recorded change (never listed): it is
    /// listed before it is answered when the server can be reached.
    pub complete: bool,
}


pub(crate) struct Node {
    pub parent: u64,
    pub name: String,
    pub is_dir: bool,
    pub size: u64,
    pub mtime: SystemTime,
    /// The server file (for a changed file: the version the change started from).
    pub remote: Option<Remote>,
    pub change: Option<Change>,
    pub listing: Option<Listing>,
    /// Counts changes of the children made here or told by the server: a server listing asked
    /// for before one of them is not applied (it would undo it, or be taken for new).
    pub generation: u64,
    pub writers: u32,
    pub uploading: bool,
    /// When an upload of it ended, and what the server had before: a listing asked for before
    /// that may show either.
    pub settled: Option<(BootTime, Option<Remote>)>,
    /// A rename or deletion of this node (or a folder above it) runs: no upload starts.
    pub busy: u32,
    /// The content key of the last open (the kernel may keep its page cache if unchanged).
    pub last_key: Option<String>,
}

impl Node {
    pub(crate) fn new(parent: u64, name: &str, is_dir: bool) -> Self {
        Self {
            parent,
            name: name.to_string(),
            is_dir,
            size: 0,
            mtime: SystemTime::now(),
            remote: None,
            change: None,
            listing: None,
            generation: 0,
            writers: 0,
            uploading: false,
            settled: None,
            busy: 0,
            last_key: None,
        }
    }

    /// Changed here, or was when a listing was asked for: the listing does not touch it.
    pub(super) fn is_ours(&self, asked: Option<BootTime>) -> bool {
        match &self.settled {
            _ if self.change.is_some() => true,
            None => self.uploading,
            Some((at, _)) => asked.map_or(self.uploading, |asked| *at >= asked),
        }
    }

    /// Whether a listing asked for before an upload of it ended shows what came after that
    /// (`row`: what it has at this name).
    pub(super) fn is_outdated<'a>(&self, asked: Option<BootTime>, row: impl FnOnce() -> Option<&'a Listed>) -> bool {
        let Some((_, before)) = self.settled.as_ref().filter(|_| self.change.is_none() && self.is_ours(asked)) else {
            return false;
        };
        match row() {
            Some(row) => {
                let shown = Some(Remote { id: row.id.clone(), version: row.version.clone() });
                !row.unfinished && shown != self.remote && shown != *before
            }
            None => before.is_some(),
        }
    }
}

pub(crate) struct Tree {
    pub nodes: HashMap<u64, Node>,
    pub(super) next: u64,
}

impl Tree {
    pub(super) fn new() -> Self {
        let mut nodes = HashMap::new();
        nodes.insert(ROOT, Node::new(ROOT, "", true));
        Self { nodes, next: ROOT + 1 }
    }

    /// The path of a node relative to the drive root, `None` if it is no longer in the tree.
    pub(crate) fn path(&self, mut ino: u64) -> Option<String> {
        let mut parts = Vec::new();
        while ino != ROOT {
            let node = self.nodes.get(&ino)?;
            if node.parent == 0 {
                return None;
            }
            parts.push(node.name.as_str());
            ino = node.parent;
        }
        parts.reverse();
        Some(parts.join("/"))
    }

    pub(crate) fn child(&self, parent: u64, name: &str) -> Option<u64> {
        self.nodes.get(&parent)?.listing.as_ref()?.children.get(name).copied()
    }

    pub(crate) fn add(&mut self, parent: u64, node: Node) -> u64 {
        let ino = self.next;
        self.next += 1;
        let name = node.name.clone();
        self.nodes.insert(ino, node);
        self.changed_in(parent);
        if let Some(listing) = self.nodes.get_mut(&parent).and_then(|p| p.listing.as_mut()) {
            listing.children.insert(name, ino);
        }
        ino
    }

    pub(super) fn changed_in(&mut self, folder: u64) {
        if let Some(node) = self.nodes.get_mut(&folder) {
            node.generation += 1;
        }
    }

    /// Take a node out of its folder (open handles keep it).
    pub(crate) fn detach(&mut self, ino: u64) {
        let Some(node) = self.nodes.get_mut(&ino) else {
            return;
        };
        let (parent, name) = (node.parent, node.name.clone());
        node.parent = 0;
        self.changed_in(parent);
        if let Some(listing) = self.nodes.get_mut(&parent).and_then(|p| p.listing.as_mut()) {
            if listing.children.get(&name) == Some(&ino) {
                listing.children.remove(&name);
            }
        }
    }

    /// `ino` and every node below it that the tree knows.
    pub(crate) fn subtree(&self, ino: u64) -> Vec<u64> {
        let mut all = vec![ino];
        let mut at = 0;
        while at < all.len() {
            if let Some(listing) = self.nodes.get(&all[at]).and_then(|n| n.listing.as_ref()) {
                all.extend(listing.children.values().copied());
            }
            at += 1;
        }
        all
    }

    pub(super) fn move_to(&mut self, ino: u64, parent: u64, name: &str) {
        self.detach(ino);
        if let Some(node) = self.nodes.get_mut(&ino) {
            node.parent = parent;
            node.name = name.to_string();
        }
        self.changed_in(parent);
        if let Some(listing) = self.nodes.get_mut(&parent).and_then(|p| p.listing.as_mut()) {
            listing.children.insert(name.to_string(), ino);
        }
    }
}
