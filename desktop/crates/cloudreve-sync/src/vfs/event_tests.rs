//! Fylvo: what the drive does with server events, and what may not come of acting on them fast,
//! against `fake_server.rs`.

use super::tests::{changed, drive, drive_with_id};
use super::*;
use crate::drive::mounts::{DriveConfig, DriveMode, Mount};
use crate::tasks::fake_server::FakeServer;
use crate::tasks::sync_tests_linux::{config, inventory};
use cloudreve_api::models::explorer::{FileEventData, FileEventType};

fn event(from: &str, to: &str) -> FileEventData {
    FileEventData { event_type: FileEventType::Modify, file_id: "x".into(), from: from.into(), to: to.into() }
}

fn told(drive: &Drive, path: &str) {
    crate::vfs::changed_on_server(drive, &[event(path, "")]);
}

async fn requests(server: &FakeServer, kind: &str, count: usize) {
    while server.count(kind) < count {
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

fn shown(drive: &Drive, name: &str) -> Option<u64> {
    Drive::find(&drive.tree(), name)
}

fn is_fresh(drive: &Drive) -> bool {
    drive.tree().nodes[&ROOT].listing.as_ref().is_some_and(|l| l.fresh_at.is_some())
}

/// Run `work` while a listing of the top folder, already made by the server, is on its way.
async fn during_a_listing(server: &FakeServer, drive: &Arc<Drive>, work: impl Future<Output = ()>) {
    let before = server.count("list");
    server.lock().held.insert("list");
    let listing = tokio::spawn({
        let drive = drive.clone();
        async move { drive.refresh_now(ROOT).await }
    });
    requests(server, "list", before + 1).await;
    work.await;
    server.lock().held.clear();
    listing.await.unwrap().unwrap();
}

#[tokio::test(flavor = "multi_thread")]
async fn an_event_makes_the_folder_old() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    for event in [event("/a ä%20.txt", ""), event("/gone/x.txt", "/a.txt"), event("/", "")] {
        drive.refresh_now(ROOT).await.unwrap();
        assert!(is_fresh(&drive));
        crate::vfs::changed_on_server(&drive, &[event]);
        assert!(!is_fresh(&drive));
    }
    drive.refresh_now(ROOT).await.unwrap();
    told(&drive, "/other/x.txt");
    assert!(is_fresh(&drive), "only the folders an event names");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_listing_asked_for_before_an_event_does_not_count() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    // The first listing of a folder, and a later one.
    for name in ["a.txt", "b.txt"] {
        during_a_listing(&server, &drive, async {
            server.put(name, "new", "v1");
            told(&drive, &format!("/{name}"));
        })
        .await;
        if !is_fresh(&drive) {
            drive.refresh_now(ROOT).await.unwrap();
        }
        assert!(shown(&drive, name).is_some(), "{name}");
    }
}

/// A folder that changes all the time is never taken for what an old listing said (a removal
/// looks whether it is empty).
#[tokio::test(flavor = "multi_thread")]
async fn who_needs_the_current_state_gets_no_old_one() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let changing = drive.clone();
    server.lock().on_list = Some(Box::new(move || told(&changing, "/a.txt")));
    assert_eq!(drive.refresh_now(ROOT).await, Err(Errno::EBUSY));
    assert_eq!(server.count("list"), 4);
    // Looking for a name that is not there asks once (and an old folder in the background), as ever.
    assert_eq!(drive.lookup(ROOT, "none.txt", false).await.unwrap_err(), Errno::ENOENT);
    assert!(server.count("list") <= 6);
    server.lock().on_list = None;
    drive.refresh_now(ROOT).await.unwrap();
}

#[tokio::test(flavor = "multi_thread")]
async fn a_listing_asked_for_before_an_upload_ended_does_not_undo_it() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", "as it was", "v1");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    for text in ["one", "two"] {
        let base = server.lock().files["a.txt"].version.clone();
        let ino = changed(&drive, "a.txt", Some(&base), text);
        during_a_listing(&server, &drive, upload(&drive, ino)).await;
        let version = server.lock().files["a.txt"].version.clone();
        assert_ne!(version, base);
        assert_eq!(shown(&drive, "a.txt"), Some(ino));
        assert_eq!(drive.tree().nodes[&ino].remote.as_ref().unwrap().version, version);
    }
    assert_eq!(server.finished(), ["a.txt"], "no conflict");

    // A new file is missing in it. It is not asked for again because of that, and what is stored
    // (for a start without the server) has the file too.
    let ino = changed(&drive, "b.txt", None, "new");
    let before = server.count("list");
    during_a_listing(&server, &drive, upload(&drive, ino)).await;
    assert_eq!(server.count("list"), before + 1);
    assert_eq!(shown(&drive, "b.txt"), Some(ino));
    let version = server.lock().files["b.txt"].version.clone();
    let stored = drive.store.load_listing("").unwrap().unwrap();
    assert!(stored.iter().any(|row| row.name == "b.txt" && row.version == version));
    // A later listing counts again.
    server.lock().files.remove("b.txt");
    drive.refresh_now(ROOT).await.unwrap();
    assert_eq!(shown(&drive, "b.txt"), None);
}

/// A listing that was asked for before an upload ended, but shows what another device did after
/// it: that is not hidden by the upload, and the next listing decides.
#[tokio::test(flavor = "multi_thread")]
async fn what_another_device_did_after_an_upload_is_not_lost() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for conflict in [false, true] {
        for deleted in [false, true] {
            let dir = tempfile::tempdir().unwrap();
            let server = FakeServer::start().await;
            server.put("a.txt", "as it was", "v1");
            let drive = drive(&server.url, dir.path()).await;
            drive.refresh_now(ROOT).await.unwrap();
            let ino = changed(&drive, "a.txt", Some(if conflict { "v0" } else { "v1" }), "mine");
            // What the server has at the end, made into a listing before the upload begins.
            match deleted {
                true => _ = server.lock().files.remove("a.txt"),
                false => server.put("a.txt", "theirs", "v3"),
            }
            let before = server.count("list");
            during_a_listing(&server, &drive, async {
                server.put("a.txt", "as it was", "v1");
                upload(&drive, ino).await;
                assert!(drive.tree().nodes[&ino].change.is_none());
                match deleted {
                    true => _ = server.lock().files.remove("a.txt"),
                    false => server.put("a.txt", "theirs", "v3"),
                }
            })
            .await;
            assert_eq!(server.count("list"), before + 2);
            let version = shown(&drive, "a.txt").and_then(|ino| drive.tree().nodes[&ino].remote.clone()).map(|r| r.version);
            assert_eq!(version.as_deref(), (!deleted).then_some("v3"), "{conflict} {deleted}");
            let stored = drive.store.load_listing("").unwrap().unwrap();
            let stored = stored.iter().find(|row| row.name == "a.txt").map(|row| row.version.as_str());
            assert_eq!(stored, (!deleted).then_some("v3"), "{conflict} {deleted}");
        }
    }
}

/// Two uploads during one listing: it may show the version before the first.
#[tokio::test(flavor = "multi_thread")]
async fn two_uploads_during_a_listing_are_not_undone() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", "as it was", "v1");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let ino = changed(&drive, "a.txt", Some("v1"), "one");
    let start = server.count("list");
    during_a_listing(&server, &drive, async {
        upload(&drive, ino).await;
        let cell = drive.cell_for(ino).unwrap().0;
        drive.truncate(ino, &cell, 2).unwrap();
        upload(&drive, ino).await;
    })
    .await;
    assert_eq!(server.content("a.txt").as_deref(), Some("on"));
    let version = server.lock().files["a.txt"].version.clone();
    assert_eq!(drive.tree().nodes[&ino].remote.as_ref().unwrap().version, version);
    assert!(server.count("list") <= start + 2);
    assert_eq!(server.finished(), ["a.txt"]);
}

/// The upload counts as running a moment longer than its change: what a listing asked for after
/// the change ended shows, counts.
#[tokio::test(flavor = "multi_thread")]
async fn a_listing_asked_for_after_an_upload_ended_counts() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", "as it was", "v2");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let ino = shown(&drive, "a.txt").unwrap();
    if let Some(node) = drive.tree().nodes.get_mut(&ino) {
        node.uploading = true;
        node.settled = Some((Instant::now(), None));
    }
    server.put("a.txt", "theirs", "v3");
    drive.refresh_now(ROOT).await.unwrap();
    assert_eq!(drive.tree().nodes[&ino].remote.as_ref().unwrap().version, "v3");
}

#[tokio::test(flavor = "multi_thread")]
async fn an_upload_of_this_pc_asks_for_no_listing_and_wakes_no_pins() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    drive.pins.lock().unwrap().push(String::new());
    for name in ["a.txt", "b.txt"] {
        let ino = changed(&drive, name, None, "mine");
        upload(&drive, ino).await;
        assert!(drive.tree().nodes[&ino].change.is_none());
    }
    assert_eq!(server.count("list"), 1);
    assert!(!pins_woken(&drive).await);
    // Unless something was missing: the next upload is a good moment to try that again.
    drive.pins_incomplete.store(true, Ordering::SeqCst);
    let ino = changed(&drive, "c.txt", None, "mine");
    upload(&drive, ino).await;
    assert!(pins_woken(&drive).await);
}

/// The server leaves out the client that a request names. The sync keeps getting its events.
#[tokio::test(flavor = "multi_thread")]
async fn the_drive_names_itself_when_it_sends_content() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for mode in [DriveMode::Drive, DriveMode::Sync] {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        let config = DriveConfig { mode, ..config(&server, dir.path()) };
        let (commands, _) = tokio::sync::mpsc::unbounded_channel();
        let mount = Mount::new(config.clone(), inventory(), commands).await;
        let file = dir.path().join("file");
        std::fs::write(&file, "text").unwrap();
        let params = UploadParams {
            local_path: file,
            remote_uri: format!("{}/a.txt", crate::tasks::fake_server::ROOT),
            file_size: 4,
            mime_type: None,
            last_modified: None,
            overwrite: false,
            previous_version: String::new(),
            content: None,
            session_id: None,
            file_id: None,
            task_id: uuid::Uuid::new_v4().to_string(),
            drive_id: config.id.clone(),
        };
        let uploader = Uploader::new(mount.cr_client.clone(), inventory(), UploaderConfig::default());
        let session = uploader.upload(params, NoProgress).await.unwrap();
        inventory().delete_upload_session(&session.id).unwrap();
        let expected = (mode == DriveMode::Drive).then(|| config.id.clone());
        assert_eq!(server.lock().uploaders, [expected]);
    }
}

async fn pins_woken(drive: &Drive) -> bool {
    tokio::time::timeout(Duration::from_millis(50), drive.pin_wake.notified()).await.is_ok()
}

/// After a conflict the file shows another version and a copy is new: a pinned folder loads
/// both, however the conflict ended. Nothing is looked through for a file outside.
#[tokio::test(flavor = "multi_thread")]
async fn pinned_files_are_loaded_again_after_a_conflict() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for pin in ["", "elsewhere"] {
        for case in ["done", "open", "written", "no answer", "gone", "older"] {
            let dir = tempfile::tempdir().unwrap();
            let server = FakeServer::start().await;
            server.put("a.txt", "theirs", "v2");
            let drive = drive(&server.url, dir.path()).await;
            drive.pins.lock().unwrap().push(pin.into());
            let ino = changed(&drive, "a.txt", Some(if case == "older" { "v2" } else { "v1" }), "mine");
            // While the copy is sent (the last case: the file itself).
            server.lock().held.insert("chunk");
            let running = tokio::spawn({
                let drive = drive.clone();
                async move { upload(&drive, ino).await }
            });
            requests(&server, "chunk", 1).await;
            match case {
                "open" => drive.tree().nodes.get_mut(&ino).unwrap().writers = 1,
                "written" => drive.tree().nodes[&ino].change.as_ref().unwrap().cell.lock().writes += 1,
                "no answer" => _ = server.lock().down.insert("info"),
                "gone" => drop(drive.tree().nodes.remove(&ino)),
                "older" => _ = server.lock().held.insert("info"),
                _ => {}
            }
            server.lock().held.remove("chunk");
            if case == "older" {
                requests(&server, "info", 1).await;
                server.put("a.txt", "another device", "v3");
                server.lock().held.clear();
            }
            running.await.unwrap();
            assert_eq!(pins_woken(&drive).await, pin.is_empty(), "{case}");
            if case == "open" {
                // Closed without another write: the server's version shows, and is loaded.
                drive.tree().nodes.get_mut(&ino).unwrap().writers = 0;
                upload(&drive, ino).await;
                assert!(drive.tree().nodes[&ino].change.is_none());
                assert_eq!(pins_woken(&drive).await, pin.is_empty(), "after the close");
            }
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn a_server_folder_in_the_place_of_a_changed_file_makes_a_conflict_copy() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    // A changed file of the server and a new one; with and without a restart in between.
    for (base, restart) in [(Some("v1"), false), (None, false), (Some("v1"), true), (None, true)] {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        if base.is_some() {
            server.put("a.txt", "as it was", "v1");
        }
        let mut drive = drive(&server.url, dir.path()).await;
        drive.refresh_now(ROOT).await.unwrap();
        let mut ino = changed(&drive, "a.txt", base, "mine");
        drive.persist_change(ino).unwrap();
        server.put_folder("a.txt");
        told(&drive, "/a.txt");
        drive.refresh_now(ROOT).await.unwrap();
        if restart {
            drive = drive_with_id(&server.url, dir.path(), drive.info.id.clone()).await;
            restore(&drive);
            ino = shown(&drive, "a.txt").unwrap();
            assert!(!drive.tree().nodes[&ino].is_dir);
            drive.refresh_now(ROOT).await.unwrap();
        }
        assert_eq!(shown(&drive, "a.txt"), Some(ino), "the change stays in sight");

        upload(&drive, ino).await;
        let copies: Vec<String> = server.finished().into_iter().filter(|name| name != "a.txt").collect();
        assert_eq!(copies.len(), 1);
        assert_eq!(server.content(&copies[0]).as_deref(), Some("mine"));
        assert!(drive.store.load_changes().unwrap().is_empty());
        // Then the folder and the copy show.
        drive.refresh_now(ROOT).await.unwrap();
        let tree = drive.tree();
        let folder = &tree.nodes[&tree.child(ROOT, "a.txt").unwrap()];
        assert!(folder.is_dir && folder.change.is_none());
        assert!(!tree.nodes[&tree.child(ROOT, &copies[0]).unwrap()].is_dir);
    }
}

/// The other way: a change below a folder that the server replaced by a file.
#[tokio::test(flavor = "multi_thread")]
async fn a_change_below_a_folder_the_server_replaced_by_a_file_stays() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put_folder("sub");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let sub = shown(&drive, "sub").unwrap();
    let file = changed(&drive, "x.txt", None, "mine");
    {
        let mut tree = drive.tree();
        tree.nodes.get_mut(&sub).unwrap().listing =
            Some(crate::vfs::drive::Listing { fresh_at: None, children: [("x.txt".to_string(), file)].into(), complete: true });
        tree.detach(file);
        tree.nodes.get_mut(&file).unwrap().parent = sub;
    }
    server.put("sub", "a file now", "v1");
    told(&drive, "/sub");
    drive.refresh_now(ROOT).await.unwrap();
    assert_eq!(shown(&drive, "sub/x.txt"), Some(file));
}

/// A listing never touches the version a local change started from.
#[tokio::test(flavor = "multi_thread")]
async fn what_the_server_changed_of_a_local_change_waits() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", "as it was", "v1");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let ino = changed(&drive, "a.txt", Some("v1"), "mine");
    server.put("a.txt", "theirs, longer", "v2");
    told(&drive, "/a.txt");
    drive.refresh_now(ROOT).await.unwrap();
    let tree = drive.tree();
    assert_eq!(tree.child(ROOT, "a.txt"), Some(ino));
    assert_eq!(tree.nodes[&ino].remote.as_ref().unwrap().version, "v1");
}
