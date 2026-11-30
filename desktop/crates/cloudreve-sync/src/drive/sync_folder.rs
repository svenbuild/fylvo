//! Fylvo: which folder the sync folder is. Another folder at the same path (the old one was
//! moved away, a disk is not mounted) must never be taken for it: its files would replace those
//! on the server, or count as deleted.

use std::path::{Path, PathBuf};

/// Where a drive's configuration keeps the identity of its sync folder.
pub const SYNC_FOLDER_ID: &str = "sync_folder_id";

#[derive(Debug)]
pub struct SyncFolder {
    path: PathBuf,
    id: Option<String>,
}

impl SyncFolder {
    /// The folder at `path` that `id` (see `identity`) names. Without one nothing is it (also
    /// for a virtual drive, whose mount point is never looked at).
    pub fn new(path: &Path, id: Option<&str>) -> Self {
        Self { path: path.to_path_buf(), id: id.map(str::to_string) }
    }

    pub fn is_original(&self) -> bool {
        self.id.is_some() && identity(&self.path) == self.id
    }
}

/// What tells a folder from any other: it stays the same when the folder's disk is taken out and
/// put in again, and after a restart.
#[cfg(target_os = "linux")]
pub fn identity(path: &Path) -> Option<String> {
    use std::os::unix::fs::MetadataExt;
    let meta = std::fs::metadata(path).ok().filter(|meta| meta.is_dir())?;
    // The device number changes with every mount, the time of birth and the number of the file
    // system (ext4: from its UUID) do not.
    let birth = meta.created().ok().and_then(|at| at.duration_since(std::time::UNIX_EPOCH).ok());
    Some(match birth {
        Some(birth) => format!("{}:{}", meta.ino(), birth.as_nanos()),
        None => format!("{}:fs{}", meta.ino(), file_system(path)?),
    })
}

/// Whether the folder at `path` may be the one `id` names after all, with another number of its
/// file system: f2fs (and xfs without CRC) make it from the device number, which another start
/// of the computer may change.
pub fn is_renumbered(path: &Path, id: &str) -> bool {
    let Some((inode, _)) = id.split_once(":fs") else { return false };
    identity(path).is_some_and(|now| now != id && now.split(':').next() == Some(inode))
}

#[cfg(target_os = "linux")]
fn file_system(path: &Path) -> Option<u64> {
    use std::os::unix::ffi::OsStrExt;
    let path = std::ffi::CString::new(path.as_os_str().as_bytes()).ok()?;
    let mut stat: libc::statvfs = unsafe { std::mem::zeroed() };
    (unsafe { libc::statvfs(path.as_ptr(), &mut stat) } == 0).then_some(stat.f_fsid as u64)
}

#[cfg(windows)]
pub fn identity(path: &Path) -> Option<String> {
    use std::os::windows::{fs::OpenOptionsExt, io::AsRawHandle};
    use windows::Win32::Foundation::HANDLE;
    use windows::Win32::Storage::FileSystem::{
        BY_HANDLE_FILE_INFORMATION, FILE_FLAG_BACKUP_SEMANTICS, GetFileInformationByHandle,
    };
    let folder = std::fs::OpenOptions::new()
        .access_mode(0)
        .custom_flags(FILE_FLAG_BACKUP_SEMANTICS.0)
        .open(path)
        .ok()?;
    if !folder.metadata().ok()?.is_dir() {
        return None;
    }
    let mut info = BY_HANDLE_FILE_INFORMATION::default();
    unsafe { GetFileInformationByHandle(HANDLE(folder.as_raw_handle()), &mut info) }.ok()?;
    Some(format!("{:x}:{:x}:{:x}", info.dwVolumeSerialNumber, info.nFileIndexHigh, info.nFileIndexLow))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_missing_or_replaced_sync_folder_is_not_the_original() {
        let dir = tempfile::tempdir().unwrap();
        let (root, away) = (dir.path().join("root"), dir.path().join("away"));
        std::fs::create_dir(&root).unwrap();
        let id = identity(&root);
        let folder = SyncFolder::new(&root, id.as_deref());
        assert!(folder.is_original());
        std::fs::rename(&root, &away).unwrap();
        assert!(!folder.is_original());
        std::fs::create_dir(&root).unwrap();
        assert!(!folder.is_original());
        std::fs::remove_dir(&root).unwrap();
        std::fs::write(&root, b"a file").unwrap();
        assert!(!folder.is_original());
        std::fs::remove_file(&root).unwrap();
        std::fs::rename(&away, &root).unwrap();
        assert!(folder.is_original());
        // Also in the next run of the app.
        assert!(SyncFolder::new(&root, id.as_deref()).is_original());
        std::fs::create_dir(&away).unwrap();
        assert!(!SyncFolder::new(&away, id.as_deref()).is_original());
        // Without a known folder nothing is it.
        assert!(!SyncFolder::new(&root, None).is_original());
    }

    /// A disk that is taken out and put in again gets another device number.
    #[test]
    #[cfg(target_os = "linux")]
    fn the_device_number_is_no_part_of_the_identity() {
        use std::os::unix::fs::MetadataExt;
        let dir = tempfile::tempdir().unwrap();
        let meta = std::fs::metadata(dir.path()).unwrap();
        if meta.created().is_ok() {
            let id = identity(dir.path()).unwrap();
            assert!(id.starts_with(&format!("{}:", meta.ino())) && !id.contains("fs"), "{id}");
        }
        assert!(file_system(dir.path()).is_some());
    }
}
