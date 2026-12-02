//! Fylvo: what the sync does with files that are being uploaded, with conflicts, with a sync
//! folder that is gone and when a drive is removed. The real drive, queue and inventory against
//! `fake_server.rs`.

use super::fake_server::{FakeServer, ROOT, TOKEN};
use super::upload::{note_failure, own_upload, refused_as_conflict};
use super::{TaskKind, TaskPayload};
use crate::drive::case::FILE_ID_KEY;
use crate::drive::local::LocalFileInfo;
use crate::drive::local_linux::{LOCAL_STATE_KEY, LocalStamp};
use crate::drive::mounts::{Credentials, DriveConfig, Mount};
use crate::drive::sync::SyncMode;
use crate::drive::sync_folder::SYNC_FOLDER_ID;
use crate::inventory::{InventoryDb, MetadataEntry, NewTaskRecord, TaskStatus, TaskUpdate};
use crate::uploader::{ProgressCallback, ProgressUpdate, UploadParams, Uploader, UploaderConfig};
use cloudreve_api::models::explorer::FileResponse;
use std::path::{Path, PathBuf};
use std::sync::{Arc, OnceLock};
use std::time::Duration;

/// One for all tests: the local state of every file is read from it (rows are kept by path).
pub(crate) fn inventory() -> Arc<InventoryDb> {
    static INVENTORY: OnceLock<(Arc<InventoryDb>, tempfile::TempDir)> = OnceLock::new();
    let (inventory, _) = INVENTORY.get_or_init(|| {
        let dir = tempfile::tempdir().unwrap();
        let inventory = Arc::new(InventoryDb::with_path(dir.path().join("meta.db")).unwrap());
        crate::drive::local_linux::set_inventory(inventory.clone());
        (inventory, dir)
    });
    inventory.clone()
}

pub(crate) fn config(server: &FakeServer, root: &Path) -> DriveConfig {
    let far = "2099-01-01T00:00:00Z".to_string();
    let folder = crate::drive::sync_folder::identity(root).map(|id| (SYNC_FOLDER_ID.to_string(), id.into()));
    DriveConfig {
        id: uuid::Uuid::new_v4().to_string(),
        name: "test".into(),
        instance_url: server.url.clone(),
        remote_path: ROOT.into(),
        credentials: Credentials {
            access_token: Some(TOKEN.into()),
            refresh_token: "refresh".into(),
            refresh_expires: far.clone(),
            access_expires: Some(far),
        },
        sync_path: root.to_path_buf(),
        // There is one, so none is fetched.
        icon_path: Some(root.to_string_lossy().to_string()),
        extra: folder.into_iter().collect(),
        ..Default::default()
    }
}

struct Drive {
    server: FakeServer,
    mount: Arc<Mount>,
    dir: tempfile::TempDir,
    _working: tokio::sync::RwLockReadGuard<'static, ()>,
}

impl Drive {
    /// A drive whose commands (the sync after a refused upload) run, without a file watcher.
    async fn start() -> Self {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let server = FakeServer::start().await;
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let (commands, _) = tokio::sync::mpsc::unbounded_channel();
        let mount = Arc::new(Mount::new(config(&server, &root), inventory(), commands).await);
        crate::drive::local_linux::register_sync_root(&root);
        mount.spawn_command_processor(mount.clone()).await;
        Self { server, mount, dir, _working }
    }

    fn root(&self) -> PathBuf {
        self.dir.path().join("Fylvo")
    }

    fn path(&self, name: &str) -> PathBuf {
        self.root().join(name)
    }

    fn write(&self, name: &str, text: &str) -> PathBuf {
        let path = self.path(name);
        std::fs::write(&path, text).unwrap();
        path
    }

    /// A file that was in sync with `version`, then changed here to `text`.
    fn write_changed(&self, name: &str, version: &str, text: &str) -> PathBuf {
        let path = self.write(name, "as it was in sync");
        let stamp = LocalStamp::of_path(&path).unwrap();
        let id = uuid::Uuid::parse_str(&self.mount.id).unwrap();
        let mut row = MetadataEntry::new(id, path.to_str().unwrap(), false).with_etag(version.to_string());
        row.metadata.insert(LOCAL_STATE_KEY.into(), stamp.encode());
        row.metadata.insert(FILE_ID_KEY.into(), format!("id-{name}"));
        inventory().upsert(&row).unwrap();
        std::fs::write(&path, text).unwrap();
        path
    }

    fn names(&self) -> Vec<String> {
        let mut names: Vec<String> = std::fs::read_dir(self.root())
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().to_string())
            .collect();
        names.sort();
        names
    }

    fn tasks(&self) -> Vec<(String, String, TaskStatus)> {
        let mut tasks: Vec<_> = inventory()
            .list_tasks(Some(&self.mount.id), None)
            .unwrap()
            .into_iter()
            .map(|t| (t.task_type, t.local_path.rsplit('/').next().unwrap().to_string(), t.status))
            .collect();
        tasks.sort_by(|a, b| (&a.0, &a.1).cmp(&(&b.0, &b.1)));
        tasks
    }

    fn add_task(&self, id: &str, name: &str, status: TaskStatus) -> String {
        let id = format!("{id}-{}", self.mount.id);
        let path = self.path(name);
        let mut task = NewTaskRecord::new(id.clone(), self.mount.id.clone(), "upload", path.to_str().unwrap());
        task.status = status;
        inventory().insert_task_if_not_exist(&task).unwrap();
        id
    }

    async fn sync(&self) -> anyhow::Result<()> {
        self.mount.sync_paths(vec![self.root()], SyncMode::FullHierarchy).await
    }

    async fn upload(&self, path: &Path) {
        self.mount.enqueue_upload(TaskPayload::upload(path.to_path_buf())).await.unwrap();
    }

    fn conflict_copy(&self) -> Option<String> {
        self.names().into_iter().find(|name| name.starts_with("__conflict__"))
    }
}

async fn wait_for(what: &str, check: impl Fn() -> bool) {
    for _ in 0..600 {
        if check() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("timed out waiting for: {what}");
}

fn refusal() -> anyhow::Error {
    let code = cloudreve_api::error::ErrorCode::StaleVersion as i32;
    anyhow::Error::new(cloudreve_api::ApiError::ApiError {
        code,
        message: String::new(),
        error_detail: None,
        correlation_id: None,
        aggregated_errors: None,
    })
}

struct NoProgress;

impl ProgressCallback for NoProgress {
    fn on_progress(&self, _update: ProgressUpdate) {}
}

async fn a_moment() {
    tokio::time::sleep(Duration::from_millis(600)).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_file_whose_upload_is_not_finished_is_left_alone() {
    let d = Drive::start().await;
    // Another device uploads `a.txt` and `b.txt` right now. `a.txt` is also new here.
    d.server.put_unfinished("a.txt", "other", 5);
    d.server.put_unfinished("b.txt", "other2", 5);
    let a = d.write("a.txt", "mine");
    d.sync().await.unwrap();
    // Not even after the server refused the upload of this one.
    d.upload(&a).await;
    wait_for("the refusal", || refused_as_conflict(&a)).await;
    a_moment().await;
    d.sync().await.unwrap();
    a_moment().await;
    assert_eq!(d.names(), ["a.txt"]);
    assert_eq!(std::fs::read(&a).unwrap(), b"mine");
    assert_eq!(d.tasks(), [("upload".into(), "a.txt".into(), TaskStatus::Failed)]);

    // Finished there: both versions are kept.
    d.server.put("a.txt", "other", "v7");
    d.server.lock().files.remove("b.txt");
    d.sync().await.unwrap();
    wait_for("both versions on the server", || d.server.finished().len() == 2).await;
    let copy = d.conflict_copy().unwrap();
    assert_eq!(std::fs::read(d.path(&copy)).unwrap(), b"mine");
    assert_eq!(d.server.content(&copy).as_deref(), Some("mine"));
    assert_eq!(d.server.content("a.txt").as_deref(), Some("other"));
}

#[tokio::test(flavor = "multi_thread")]
async fn an_upload_of_this_pc_that_was_never_finished_is_taken_up_again() {
    let d = Drive::start().await;
    let a = d.write("a.txt", "mine");
    // The network goes while the file uploads: neither the chunk nor the cancel is answered.
    d.server.lock().down.extend(["chunk", "cancel"]);
    let uploader = Uploader::new(
        d.mount.cr_client.clone(),
        inventory(),
        UploaderConfig { max_retries: 0, ..Default::default() },
    );
    let params = UploadParams {
        local_path: a.clone(),
        remote_uri: format!("{ROOT}/a.txt"),
        file_size: 4,
        mime_type: None,
        last_modified: None,
        overwrite: false,
        content: None,
        file_id: None,
        previous_version: String::new(),
        session_id: None,
        task_id: "t".into(),
        drive_id: d.mount.id.clone(),
    };
    assert!(uploader.upload(params.clone(), NoProgress).await.is_err());
    let session = || inventory().get_upload_session_by_path(a.to_str().unwrap()).unwrap();
    assert_eq!(session().unwrap().session_id(), d.server.session(1));
    // Still no answer to the cancel: no second session either.
    assert!(uploader.upload(params, NoProgress).await.is_err());
    assert_eq!(session().unwrap().session_id(), d.server.session(1));
    assert_eq!(d.server.lock().log.iter().filter(|l| l.starts_with("create")).count(), 1);

    // The network is back: the sync removes what is left and uploads the file, no copy.
    d.server.lock().down.clear();
    d.sync().await.unwrap();
    wait_for("the upload", || d.server.content("a.txt").as_deref() == Some("mine")).await;
    wait_for("in sync", || LocalFileInfo::from_path(&a).unwrap().in_sync()).await;
    assert_eq!(d.names(), ["a.txt"]);
    assert!(session().is_none());
}

/// The server began an upload, its answer got lost: the sync takes it back and starts over.
#[tokio::test(flavor = "multi_thread")]
async fn an_upload_whose_begin_was_not_answered_is_taken_up_again() {
    for base in [None, Some("v1")] {
        let d = Drive::start().await;
        d.server.lock().named = true;
        let a = match base {
            Some(version) => {
                d.server.put("a.txt", "as it was in sync", version);
                d.write_changed("a.txt", version, "mine, changed")
            }
            None => d.write("a.txt", "mine, changed"),
        };
        d.server.lock().lost.insert("create");
        let uploader = Uploader::new(d.mount.cr_client.clone(), inventory(), UploaderConfig::default());
        let previous_version = base.unwrap_or_default().to_string();
        let params = UploadParams { overwrite: base.is_some(), previous_version, ..d.params(&a) };
        assert!(uploader.upload(params, NoProgress).await.is_err());
        let session = || inventory().get_upload_session_by_path(a.to_str().unwrap()).unwrap();
        let id = session().unwrap().session_id().to_string();

        d.server.lock().lost.clear();
        d.sync().await.unwrap();
        wait_for("the upload", || d.server.content("a.txt").as_deref() == Some("mine, changed")).await;
        wait_for("in sync", || LocalFileInfo::from_path(&a).unwrap().in_sync()).await;
        assert_eq!(d.names(), ["a.txt"]);
        assert_eq!(d.server.finished(), ["a.txt"]);
        let cancels: Vec<String> = d.server.lock().log.iter().filter(|l| l.starts_with("cancel")).cloned().collect();
        assert_eq!(cancels, [format!("cancel {id}")]);
        wait_for("the session forgotten", || session().is_none()).await;
    }
}

/// A begin that never reached the server, while another device uploads there: that is left alone.
#[tokio::test(flavor = "multi_thread")]
async fn an_upload_of_another_device_is_not_taken_back() {
    let d = Drive::start().await;
    d.server.lock().named = true;
    let a = d.write("a.txt", "mine");
    d.server.lock().down.insert("create");
    let uploader = Uploader::new(d.mount.cr_client.clone(), inventory(), UploaderConfig::default());
    assert!(uploader.upload(d.params(&a), NoProgress).await.is_err());
    d.server.lock().down.clear();
    d.server.put_unfinished("a.txt", "other", 5);
    assert!(uploader.upload(d.params(&a), NoProgress).await.is_err());
    assert!(!d.server.lock().log.contains(&"cancel other".to_string()));
    assert_eq!(d.server.lock().files["a.txt"].session.as_deref(), Some("other"));
    assert!(inventory().get_upload_session_by_path(a.to_str().unwrap()).unwrap().is_none());
}

#[tokio::test(flavor = "multi_thread")]
async fn no_conflict_copy_while_an_upload_of_the_file_runs() {
    let d = Drive::start().await;
    d.server.put("a.txt", "theirs", "v2");
    let a = d.write_changed("a.txt", "v1", "mine, changed");
    // Refused before, and tried again right now.
    note_failure(&a, &refusal(), false);
    assert!(refused_as_conflict(&a));
    let running = d.add_task("running", "a.txt", TaskStatus::Running);
    assert!(d.sync().await.is_err());
    assert_eq!(d.names(), ["a.txt"]);
    assert_eq!(std::fs::read(&a).unwrap(), b"mine, changed");
    assert_eq!(d.tasks(), [("upload".into(), "a.txt".into(), TaskStatus::Running)]);

    // The upload came through and its row is there: nothing to keep apart.
    inventory()
        .update_task(&running, TaskUpdate { status: Some(TaskStatus::Completed), ..Default::default() })
        .unwrap();
    d.server.put("a.txt", "mine, changed", "v3");
    d.write_changed("a.txt", "v3", "mine, changed");
    let row = inventory().query_by_path(a.to_str().unwrap()).unwrap().unwrap();
    let mut row = MetadataEntry::from(&row);
    row.metadata.insert(LOCAL_STATE_KEY.into(), LocalStamp::of_path(&a).unwrap().encode());
    inventory().upsert(&row).unwrap();
    d.sync().await.unwrap();
    assert_eq!(d.names(), ["a.txt"]);
}

#[tokio::test(flavor = "multi_thread")]
async fn both_sides_changed_keeps_both() {
    let d = Drive::start().await;
    d.server.put("a.txt", "theirs", "v2");
    let a = d.write_changed("a.txt", "v1", "mine, changed");
    // A sync pass leaves the decision to the server; its refusal makes the copy.
    d.sync().await.unwrap();
    wait_for("the conflict copy on the server", || d.server.finished().len() == 2).await;
    let copy = d.conflict_copy().unwrap();
    assert_eq!(std::fs::read(d.path(&copy)).unwrap(), b"mine, changed");
    wait_for("the server's version here", || std::fs::read(&a).is_ok_and(|t| t == b"theirs")).await;
    wait_for("in sync", || LocalFileInfo::from_path(&a).unwrap().in_sync()).await;
    assert_eq!(d.server.content("a.txt").as_deref(), Some("theirs"));
    assert_eq!(d.server.content(&copy).as_deref(), Some("mine, changed"));
    assert!(d.mount.unresolved_failures().unwrap().is_empty(), "the refusal is settled");
    assert!(!refused_as_conflict(&a));
}

#[tokio::test(flavor = "multi_thread")]
async fn the_same_bytes_on_both_sides_are_no_conflict() {
    let d = Drive::start().await;
    // The server has the upload, its answer got lost: the row still names the old version.
    d.server.put("a.txt", "mine, changed", "v2");
    let a = d.write_changed("a.txt", "v1", "mine, changed");
    d.upload(&a).await;
    wait_for("in sync", || LocalFileInfo::from_path(&a).unwrap().in_sync()).await;
    let row = inventory().query_by_path(a.to_str().unwrap()).unwrap().unwrap();
    assert_eq!(row.etag, "v2");
    a_moment().await;
    assert_eq!(d.names(), ["a.txt"]);
    assert_eq!(d.tasks(), [("upload".into(), "a.txt".into(), TaskStatus::Completed)]);
}

#[tokio::test(flavor = "multi_thread")]
async fn nothing_is_uploaded_from_a_folder_that_took_the_place_of_the_sync_folder() {
    let d = Drive::start().await;
    d.server.put("a.txt", "as it was in sync", "v1");
    let a = d.write_changed("a.txt", "v1", "mine, changed");
    let away = d.dir.path().join("away");
    std::fs::rename(d.root(), &away).unwrap();
    std::fs::create_dir(d.root()).unwrap();
    d.write("a.txt", "a file of another folder");

    d.upload(&a).await;
    d.mount.task_queue.enqueue(TaskPayload::download(d.path("b.txt"))).await.unwrap();
    assert!(d.sync().await.is_err());
    a_moment().await;
    assert_eq!(d.server.content("a.txt").as_deref(), Some("as it was in sync"));
    assert!(d.tasks().iter().all(|(_, _, status)| *status == TaskStatus::Pending), "{:?}", d.tasks());
    assert_eq!(d.names(), ["a.txt"]);
    // Nor with a chunk that starts after the folder was replaced.
    let config = UploaderConfig { max_retries: 0, folder: Some(d.mount.task_queue.folder.clone()), ..Default::default() };
    let uploader = Uploader::new(d.mount.cr_client.clone(), inventory(), config);
    let params = UploadParams {
        local_path: a.clone(),
        remote_uri: format!("{ROOT}/a.txt"),
        file_size: 24,
        mime_type: None,
        last_modified: None,
        overwrite: true,
        content: None,
        file_id: None,
        previous_version: "v1".into(),
        session_id: None,
        task_id: "t".into(),
        drive_id: d.mount.id.clone(),
    };
    let err = uploader.upload(params, NoProgress).await.unwrap_err();
    assert!(super::upload::is_temporary(&err), "{err:?}");
    assert!(!d.server.lock().log.iter().any(|l| l.starts_with("chunk")));

    // The folder is back: its file goes up.
    std::fs::remove_dir_all(d.root()).unwrap();
    std::fs::rename(&away, d.root()).unwrap();
    wait_for("the upload", || d.server.content("a.txt").as_deref() == Some("mine, changed")).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_removal_waits_for_uploads_and_tries_waiting_retries_now() {
    let d = Drive::start().await;
    let a = d.write("a.txt", "mine");
    // Failed on the way: the next try is a minute away.
    d.server.lock().down.insert("create");
    d.upload(&a).await;
    wait_for("the failure", || d.tasks() == [("upload".into(), "a.txt".into(), TaskStatus::Failed)]).await;
    // Still no connection: the file is named.
    let open = d.mount.finish_uploads().await.unwrap();
    assert_eq!(open, [a.to_str().unwrap()]);
    // The drive goes on: uploads are still taken.
    d.server.lock().down.clear();
    let b = d.write("b.txt", "more");
    d.upload(&b).await;
    let running = d.add_task("running", "big.bin", TaskStatus::Running);
    let mount = d.mount.clone();
    let removal = tokio::spawn(async move { mount.finish_uploads().await });
    wait_for("the retry", || d.server.content("a.txt").as_deref() == Some("mine")).await;
    a_moment().await;
    assert!(!removal.is_finished(), "an upload runs");
    inventory()
        .update_task(&running, TaskUpdate { status: Some(TaskStatus::Completed), ..Default::default() })
        .unwrap();
    assert!(removal.await.unwrap().unwrap().is_empty());
    // Closed now: an upload that comes after this one would be cut off.
    assert!(d.mount.enqueue_upload(TaskPayload::upload(d.write("c.txt", "late"))).await.is_err());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_removal_without_the_sync_folder_names_what_waits() {
    let d = Drive::start().await;
    let a = d.write("a.txt", "mine");
    std::fs::rename(d.root(), d.dir.path().join("away")).unwrap();
    assert!(d.mount.finish_uploads().await.unwrap().is_empty());
    d.upload(&a).await;
    assert_eq!(d.mount.finish_uploads().await.unwrap(), [a.to_str().unwrap()]);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_refused_upload_goes_on_when_it_is_saved_again_meanwhile() {
    let d = Drive::start().await;
    let a = d.write("a.txt", "mine");
    d.server.lock().refuse = Some(40051);
    d.upload(&a).await;
    wait_for("the refusal", || d.tasks() == [("upload".into(), "a.txt".into(), TaskStatus::Failed)]).await;
    // Full: waits long, but not for ever, and the sync does not send it on every pass.
    let wait = super::upload::automatic_retry_after(&a);
    assert!(wait > Duration::from_secs(3000) && wait <= Duration::from_secs(3600), "{wait:?}");
    assert!(super::failed_recently(&a));
    // A change of the file is uploaded at once.
    d.server.lock().refuse = None;
    std::fs::write(&a, "mine, smaller").unwrap();
    d.upload(&a).await;
    wait_for("the upload", || d.server.content("a.txt").as_deref() == Some("mine, smaller")).await;
    assert!(!super::failed_recently(&a));
}

#[tokio::test(flavor = "multi_thread")]
async fn failures_that_are_settled_are_forgotten() {
    let d = Drive::start().await;
    let failed = |id: &str, kind: TaskKind, name: &str| {
        let id = format!("{id}-{}", d.mount.id);
        let path = d.path(name);
        let mut task = NewTaskRecord::new(id, d.mount.id.clone(), kind.as_str().to_string(), path.to_str().unwrap());
        task.status = TaskStatus::Failed;
        task.updated_at = 1000;
        inventory().insert_task_if_not_exist(&task).unwrap();
    };
    let open = || -> Vec<String> {
        d.mount.unresolved_failures().unwrap().into_iter().map(|t| t.local_path.rsplit('/').next().unwrap().to_string()).collect()
    };
    failed("gone", TaskKind::Upload, "gone.txt");
    let synced = d.write_changed("synced.txt", "v1", "x");
    let row = inventory().query_by_path(synced.to_str().unwrap()).unwrap().unwrap();
    let mut row = MetadataEntry::from(&row);
    row.metadata.insert(LOCAL_STATE_KEY.into(), LocalStamp::of_path(&synced).unwrap().encode());
    inventory().upsert(&row).unwrap();
    failed("synced", TaskKind::Upload, "synced.txt");
    failed("download", TaskKind::Download, "deleted on the server.txt");
    d.write("changed.txt", "mine");
    failed("changed", TaskKind::Upload, "changed.txt");
    let mut names = open();
    names.sort();
    assert_eq!(names, ["changed.txt", "deleted on the server.txt"]);
    // A folder that is gone settles nothing.
    let away = d.dir.path().join("away");
    std::fs::rename(d.root(), &away).unwrap();
    assert_eq!(open().len(), 2);
    std::fs::rename(&away, d.root()).unwrap();
    // A pass over the whole drive asks for every download that is still needed.
    d.server.put("synced.txt", "x", "v1");
    d.sync().await.unwrap();
    assert_eq!(open(), ["changed.txt"]);
}

impl Drive {
    fn requests(&self, kind: &str) -> usize {
        self.server.lock().log.iter().filter(|line| line.starts_with(kind)).count()
    }

    fn version(&self, path: &Path) -> Option<String> {
        inventory().query_by_path(path.to_str().unwrap()).unwrap().map(|row| row.etag)
    }

    fn params(&self, path: &Path) -> UploadParams {
        UploadParams {
            local_path: path.to_path_buf(),
            remote_uri: format!("{ROOT}/{}", path.file_name().unwrap().to_str().unwrap()),
            file_size: std::fs::metadata(path).unwrap().len(),
            mime_type: None,
            last_modified: None,
            overwrite: false,
            content: LocalStamp::of_path(path).map(|stamp| stamp.encode()),
            file_id: None,
            previous_version: String::new(),
            session_id: None,
            task_id: "t".into(),
            drive_id: self.mount.id.clone(),
        }
    }
}

/// More than is compared byte by byte.
fn big(letter: &str) -> String {
    letter.repeat(70 * 1024)
}

#[tokio::test(flavor = "multi_thread")]
async fn a_finished_upload_whose_answer_got_lost_is_asked_for() {
    let d = Drive::start().await;
    let a = d.write("a.txt", &big("a"));
    d.server.lock().lost.insert("chunk");
    let config = UploaderConfig { max_retries: 0, ..Default::default() };
    let uploader = Uploader::new(d.mount.cr_client.clone(), inventory(), config);
    let session = uploader.upload(d.params(&a), NoProgress).await.unwrap();
    assert_eq!(session.credential().entity_id, Some(format!("v-{}", d.server.session(1))));
    assert_eq!(d.requests("cancel"), 0);
    // Not while the server cannot be asked: the session stays until it can.
    let b = d.write("b.txt", &big("b"));
    d.server.lock().down.insert("info");
    assert!(uploader.upload(d.params(&b), NoProgress).await.is_err());
    assert!(uploader.upload(d.params(&b), NoProgress).await.is_err());
    assert_eq!(d.requests("create b.txt"), 1);
    assert_eq!(d.requests("cancel"), 0);
    // Found at the next upload: in sync, without sending it again.
    d.server.lock().down.clear();
    d.upload(&b).await;
    wait_for("in sync", || LocalFileInfo::from_path(&b).unwrap().in_sync()).await;
    assert_eq!(d.version(&b), Some(format!("v-{}", d.server.session(2))));
    assert_eq!(d.requests("chunk"), 2);
    assert_eq!(d.names(), ["a.txt", "b.txt"]);
    assert!(inventory().get_upload_session_by_path(b.to_str().unwrap()).unwrap().is_none());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_finished_upload_is_known_until_its_version_is_noted() {
    let d = Drive::start().await;
    d.server.put("a.txt", "as it was in sync", "v1");
    let a = d.write_changed("a.txt", "v1", &big("a"));
    // The upload is finished, then the connection goes.
    d.server.lock().down.insert("info");
    d.upload(&a).await;
    let failed = [("upload".to_string(), "a.txt".to_string(), TaskStatus::Failed)];
    wait_for("the failure", || d.tasks() == failed).await;
    assert_eq!(d.version(&a).as_deref(), Some("v1"));
    d.server.lock().down.clear();
    // Saved again meanwhile: the new content follows as the next version, no copy.
    std::fs::write(&a, big("b")).unwrap();
    d.upload(&a).await;
    wait_for("the new content", || d.server.content("a.txt") == Some(big("b"))).await;
    wait_for("in sync", || LocalFileInfo::from_path(&a).unwrap().in_sync()).await;
    assert_eq!(d.version(&a), d.server.lock().files.get("a.txt").map(|file| file.version.clone()));
    assert_eq!(d.names(), ["a.txt"]);
    assert_eq!(d.server.finished(), ["a.txt"]);
    assert!(!refused_as_conflict(&a));

    // What another device saved since is a conflict as ever.
    d.server.lock().down.insert("info");
    std::fs::write(&a, big("c")).unwrap();
    d.upload(&a).await;
    wait_for("the failure", || d.tasks().iter().any(|task| *task == failed[0]) && d.requests("chunk") == 3).await;
    d.server.put("a.txt", &big("d"), "v9");
    d.server.lock().down.clear();
    d.upload(&a).await;
    wait_for("both versions on the server", || d.server.finished().len() == 2).await;
    let copy = d.conflict_copy().unwrap();
    assert_eq!(d.server.content(&copy), Some(big("c")));
    assert_eq!(d.server.content("a.txt"), Some(big("d")));
}

impl Drive {
    /// Upload `path`. It reaches the server, whose answer does not arrive.
    async fn upload_unanswered(&self, path: &Path) {
        self.server.lock().down.insert("info");
        self.upload(path).await;
        let name = path.file_name().unwrap().to_str().unwrap();
        let failed = ("upload".to_string(), name.to_string(), TaskStatus::Failed);
        wait_for("the failure", || self.tasks().contains(&failed)).await;
        assert!(self.server.finished().contains(&name.to_string()));
        self.server.lock().down.clear();
    }

    /// Both the server's `name` and what is here are kept.
    async fn both_are_kept(&self, name: &str, theirs: &str, mine: &str) {
        let copy = || self.server.finished().into_iter().find(|n| n.starts_with("__conflict__"));
        wait_for("the conflict copy on the server", || copy().is_some()).await;
        assert_eq!(self.server.content(&copy().unwrap()).as_deref(), Some(mine));
        wait_for("in sync", || LocalFileInfo::from_path(&self.path(name)).unwrap().in_sync()).await;
        assert_eq!(std::fs::read_to_string(self.path(name)).unwrap(), theirs);
        assert_eq!(self.server.content(name).as_deref(), Some(theirs));
    }
}

/// A copy made on the server has the very version this PC's upload made.
#[tokio::test(flavor = "multi_thread")]
async fn a_copy_on_the_server_is_not_taken_for_an_upload_of_this_pc() {
    let d = Drive::start().await;
    let a = d.write("a.txt", &big("a"));
    d.upload_unanswered(&a).await;
    d.server.copy("a.txt", "b.txt");
    // (Not even with content that looks like it: on Windows only its size and time tell.)
    let version = format!("v-{}", d.server.session(1));
    let file = FileResponse { primary_entity: Some(version), ..Default::default() };
    let own = |name| own_upload(&inventory(), &d.mount.id, &format!("{ROOT}/{name}"), &file, "");
    assert!(own("a.txt").is_some() && own("b.txt").is_none());
    // `b.txt` is new here as well.
    let b = d.write("b.txt", &big("b"));
    d.upload(&b).await;
    d.both_are_kept("b.txt", &big("a"), &big("b")).await;
    // The upload itself is still known for what it is.
    d.upload(&a).await;
    wait_for("in sync", || LocalFileInfo::from_path(&a).unwrap().in_sync()).await;
    assert_eq!(d.server.finished().len(), 3);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_copy_in_the_place_of_the_file_is_not_taken_for_it() {
    let d = Drive::start().await;
    d.server.put("a.txt", "as it was in sync", "v1");
    let a = d.write_changed("a.txt", "v1", &big("a"));
    d.upload_unanswered(&a).await;
    // The file was moved away on the server, and a copy of it put there.
    d.server.copy("a.txt", "a.txt");
    std::fs::write(&a, big("b")).unwrap();
    d.upload(&a).await;
    d.both_are_kept("a.txt", &big("a"), &big("b")).await;
}

/// Which file a new one became on the server is not known before its answer arrives.
#[tokio::test(flavor = "multi_thread")]
async fn a_new_file_saved_again_before_the_answer_is_kept_apart() {
    let d = Drive::start().await;
    let a = d.write("a.txt", &big("a"));
    d.upload_unanswered(&a).await;
    std::fs::write(&a, big("b")).unwrap();
    d.upload(&a).await;
    d.both_are_kept("a.txt", &big("a"), &big("b")).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_file_excluded_after_it_failed_is_not_uploaded() {
    let d = Drive::start().await;
    let a = d.write("a.txt", "mine");
    d.server.lock().refuse = Some(40051);
    d.upload(&a).await;
    wait_for("the refusal", || d.tasks() == [("upload".into(), "a.txt".into(), TaskStatus::Failed)]).await;
    d.mount.update_ignore_patterns(vec!["a.txt".into()]).await.unwrap();
    d.server.lock().refuse = None;
    assert!(d.mount.unresolved_failures().unwrap().is_empty(), "nothing to tell the user");
    // Neither the retry nor a task that waited.
    assert!(d.mount.finish_uploads().await.unwrap().is_empty());
    assert_eq!(d.requests("create"), 1);
    assert!(d.server.finished().is_empty());
    assert_eq!(std::fs::read(&a).unwrap(), b"mine");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_removal_tries_a_file_that_is_written_all_the_time_once() {
    let d = Drive::start().await;
    let log = d.write("busy.log", "x");
    d.server.lock().written = Some(log.clone());
    d.upload(&log).await;
    wait_for("the brake", || d.requests("chunk") == 4).await;
    a_moment().await;
    let open = tokio::time::timeout(Duration::from_secs(20), d.mount.finish_uploads()).await;
    assert_eq!(open.expect("no versions without end").unwrap(), [log.to_str().unwrap()]);
    assert_eq!(d.requests("chunk"), 5);
    // Closed there: the user disconnects again and it goes up.
    d.server.lock().written = None;
    assert!(d.mount.finish_uploads().await.unwrap().is_empty());
    assert_eq!(d.server.content("busy.log"), Some(std::fs::read_to_string(&log).unwrap()));
}

/// `name` is synced as it is on the server.
fn note_synced(d: &Drive, name: &str, id: &str) -> PathBuf {
    let path = d.write(name, "as on the server");
    let drive = uuid::Uuid::parse_str(&d.mount.id).unwrap();
    let mut row = MetadataEntry::new(drive, path.to_str().unwrap(), false).with_etag("v1");
    row.updated_at = chrono::DateTime::parse_from_rfc3339("2026-11-19T10:00:00Z").unwrap().timestamp();
    row.metadata.insert(LOCAL_STATE_KEY.into(), LocalStamp::of_path(&path).unwrap().encode());
    if !id.is_empty() {
        row.metadata.insert(FILE_ID_KEY.into(), id.into());
    }
    inventory().upsert(&row).unwrap();
    d.server.put(name, "as on the server", "v1");
    path
}

fn known_id(path: &Path) -> Option<String> {
    let row = inventory().query_by_path(path.to_str().unwrap()).unwrap();
    row.and_then(|row| row.metadata.get(FILE_ID_KEY).cloned())
}

#[tokio::test(flavor = "multi_thread")]
async fn a_deletion_does_not_take_a_file_that_was_replaced_a_moment_ago() {
    let d = Drive::start().await;
    let (a, b) = (note_synced(&d, "a.txt", "id-a.txt"), note_synced(&d, "b.txt", "id-b.txt"));
    std::fs::remove_file(&a).unwrap();
    std::fs::remove_file(&b).unwrap();
    // After the check of the app and before the deletion reaches the server.
    d.server.lock().replaced_after_info = Some("a.txt".into());
    d.mount.remove_paths(vec![a.clone(), b.clone()]).await;
    assert_eq!(d.requests("delete"), 2);
    assert_eq!(d.server.finished(), ["a.txt"], "the other one is gone");
    d.server.lock().replaced_after_info = None;
    d.sync().await.unwrap();
    wait_for("the file of the server", || a.exists()).await;
    wait_for("its id", || known_id(&a).as_deref() == Some("another")).await;
    assert!(known_id(&b).is_none());
    // Now it is the file that is here.
    std::fs::remove_file(&a).unwrap();
    d.mount.remove_paths(vec![a]).await;
    assert!(d.server.finished().is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_rename_does_not_take_a_file_that_was_replaced_a_moment_ago() {
    let d = Drive::start().await;
    let a = note_synced(&d, "a.txt", "id-a.txt");
    let b = d.path("b.txt");
    d.server.lock().replaced_after_info = Some("a.txt".into());
    std::fs::rename(&a, &b).unwrap();
    d.mount.process_rename_linux(a.clone(), b.clone()).await.unwrap();
    // The file here is a new one, as when the app itself saw the replacement.
    wait_for("both", || d.server.finished() == ["a.txt", "b.txt"]).await;
    assert_eq!(d.server.lock().files["a.txt"].id, "another");
    assert!(b.exists());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_refused_rename_works_once_the_row_knows_the_other_file() {
    let d = Drive::start().await;
    let c = note_synced(&d, "c.txt", "id-c.txt");
    // The same content under another id: a copy that took the place.
    d.server.lock().files.get_mut("c.txt").unwrap().id = "another".into();
    assert!(d.mount.rename(c.clone(), d.path("d.txt")).await.is_err());
    assert!(d.server.content("c.txt").is_some());
    wait_for("the id", || known_id(&c).as_deref() == Some("another")).await;
    d.mount.rename(c, d.path("d.txt")).await.unwrap();
    assert_eq!(d.server.finished(), ["d.txt"]);
}

#[tokio::test(flavor = "multi_thread")]
async fn older_servers_and_rows_without_ids_work_as_before() {
    let d = Drive::start().await;
    d.server.lock().ignores_ids = true;
    let a = note_synced(&d, "a.txt", "old");
    d.mount.rename(a, d.path("b.txt")).await.unwrap();
    assert_eq!(d.server.finished(), ["b.txt"]);

    d.server.lock().ignores_ids = false;
    let c = note_synced(&d, "c.txt", "");
    assert!(d.mount.ids_of([(&format!("{ROOT}/c.txt"), &c)]).is_none());
    d.mount.rename(c, d.path("d.txt")).await.unwrap();
    assert_eq!(d.server.finished(), ["b.txt", "d.txt"]);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_save_does_not_go_over_a_copy_that_took_the_place() {
    let d = Drive::start().await;
    let a = note_synced(&d, "a.txt", "id-a.txt");
    let b = note_synced(&d, "b.txt", "id-b.txt");
    // Another file, with the very same version.
    d.server.lock().files.get_mut("a.txt").unwrap().id = "another".into();
    std::fs::write(&a, "changed here").unwrap();
    std::fs::write(&b, "changed here too").unwrap();
    d.upload(&a).await;
    d.upload(&b).await;
    wait_for("the refusal", || d.requests("create") >= 2).await;
    a_moment().await;
    assert_eq!(d.server.content("a.txt").as_deref(), Some("as on the server"));
    wait_for("the other file", || d.server.content("b.txt").as_deref() == Some("changed here too")).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn the_ids_of_many_files_are_read_in_portions() {
    let d = Drive::start().await;
    let drive = uuid::Uuid::parse_str(&d.mount.id).unwrap();
    let mut files = std::collections::HashMap::new();
    for n in 0..1000 {
        let path = d.path(&format!("{n}.txt"));
        let mut row = MetadataEntry::new(drive, path.to_str().unwrap(), false).with_etag("v1");
        row.metadata.insert(FILE_ID_KEY.into(), if n == 0 { String::new() } else { format!("id-{n}") });
        inventory().upsert(&row).unwrap();
        files.insert(format!("{ROOT}/{n}.txt"), path);
    }
    files.insert(format!("{ROOT}/new.txt"), d.path("new.txt"));
    let before = crate::inventory::CONNECTIONS.get();
    let ids = d.mount.ids_of(&files).unwrap();
    // Once, in portions of 500 (query_by_paths).
    assert_eq!(crate::inventory::CONNECTIONS.get() - before, 1);
    assert_eq!(ids.len(), 999);
    assert_eq!(ids[&format!("{ROOT}/7.txt")], "id-7");
}

impl Drive {
    /// With the connection for events, as after a start of the app.
    async fn listen(&self, resumed: bool) {
        self.server.lock().resumed = resumed;
        self.mount.spawn_remote_event_processor(self.mount.clone()).await;
        let _ = tokio::time::timeout(Duration::from_secs(10), async {
            while !self.mount.get_status_flags().await.is_event_push_subscribed() {
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
        })
        .await
        .expect("connected");
    }
}

/// Fylvo: the server kept its events, but nobody told it what changed here.
#[tokio::test(flavor = "multi_thread")]
async fn what_changed_while_the_app_was_closed_is_uploaded_after_the_start() {
    let d = Drive::start().await;
    d.server.put("old.txt", "as it was in sync", "v1");
    d.write_changed("old.txt", "v1", "changed while closed");
    d.write("new.txt", "made while closed");
    d.listen(true).await;
    wait_for("the new file", || d.server.content("new.txt").as_deref() == Some("made while closed")).await;
    wait_for("the change", || d.server.content("old.txt").as_deref() == Some("changed while closed")).await;
    assert_eq!(d.conflict_copy(), None);
}

#[tokio::test(flavor = "multi_thread")]
async fn both_changed_while_the_app_was_closed() {
    let d = Drive::start().await;
    d.server.put("a.txt", "theirs, newer", "v2");
    d.write_changed("a.txt", "v1", "mine");
    d.listen(true).await;
    d.both_are_kept("a.txt", "theirs, newer", "mine").await;
}

#[tokio::test(flavor = "multi_thread")]
async fn only_the_start_compares_everything() {
    for resumed in [true, false] {
        let d = Drive::start().await;
        d.listen(resumed).await;
        wait_for("the comparison", || d.requests("list") > 0).await;
        tokio::time::sleep(Duration::from_secs(1)).await;
        let lists = d.requests("list");
        // The connection is lost for a moment.
        let events = d.requests("events");
        d.server.lock().resumed = true;
        d.server.lock().streams.clear();
        wait_for("the next stream", || d.requests("events") > events).await;
        tokio::time::sleep(Duration::from_secs(1)).await;
        assert_eq!(d.requests("list"), lists, "{resumed}");
    }
}

/// Fylvo: what the server sent into a stream that went silent can be lost, and the server cannot
/// know it: the line was quiet, so nothing failed there.
#[tokio::test(flavor = "multi_thread")]
async fn after_a_silent_stream_everything_is_compared() {
    let d = Drive::start().await;
    d.listen(true).await;
    wait_for("the comparison", || d.requests("list") > 0).await;
    tokio::time::sleep(Duration::from_secs(1)).await;
    let events = d.requests("events");
    d.server.lock().silent = true;
    d.server.put("meanwhile.txt", "sent into the silent stream", "v1");
    wait_for("the next stream", || d.requests("events") > events).await;
    d.server.lock().silent = false;
    wait_for("the file", || std::fs::read(d.path("meanwhile.txt")).is_ok_and(|t| t == b"sent into the silent stream")).await;
}
