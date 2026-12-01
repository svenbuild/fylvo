//! Fylvo: uploads the app was killed in, and those whose answer got lost, against `fake_server.rs`.

use super::tests::{big, changed, drive, drive_with_id};
use super::*;
use crate::tasks::fake_server::FakeServer;
use crate::tasks::sync_tests_linux::inventory;

/// A server that takes the client's id for an upload session.
async fn start() -> FakeServer {
    let server = FakeServer::start().await;
    server.lock().named = true;
    server
}

/// Upload `ino` until the server has a request `request` it does not answer, then the app is
/// killed and started again. Returns the drive and the file as they are then.
async fn killed_at(request: &'static str, server: &FakeServer, drive: Arc<Drive>, ino: u64) -> (Arc<Drive>, u64) {
    drive.persist_change(ino).unwrap();
    let name = drive.tree().path(ino).unwrap();
    cut_at(request, server, &drive, ino).await;
    let drive = restarted(&drive).await;
    let ino = Drive::find(&drive.tree(), &name).unwrap();
    (drive, ino)
}

/// The same without a restart: the upload just ends there.
async fn cut_at(request: &'static str, server: &FakeServer, drive: &Arc<Drive>, ino: u64) {
    server.lock().stuck.insert(request);
    let running = tokio::spawn({
        let drive = drive.clone();
        async move { upload(&drive, ino).await }
    });
    while !server.lock().log.iter().any(|line| line.starts_with(request)) {
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
    tokio::time::sleep(Duration::from_millis(50)).await;
    running.abort();
    let _ = running.await;
    server.lock().stuck.clear();
}

async fn restarted(drive: &Drive) -> Arc<Drive> {
    let again = drive_with_id(&drive.info.instance_url, &drive.info.data_dir, drive.info.id.clone()).await;
    restore(&again);
    again
}

fn sessions(drive: &Drive) -> Vec<UploadSession> {
    inventory().upload_sessions(&drive.info.id).unwrap()
}

fn staged(drive: &Drive) -> usize {
    std::fs::read_dir(drive.info.data_dir.join("staging")).unwrap().count()
}

fn cancels(server: &FakeServer) -> Vec<String> {
    server.lock().log.iter().filter(|line| line.starts_with("cancel")).cloned().collect()
}

fn assert_arrived(server: &FakeServer, drive: &Drive, ino: u64, name: &str, text: &str) {
    assert_eq!(server.lock().files.keys().collect::<Vec<_>>(), [name], "no other file");
    assert_eq!(server.finished(), [name]);
    assert!(server.content(name).as_deref() == Some(text), "the content");
    assert!(drive.tree().nodes[&ino].change.is_none());
    assert!(sessions(drive).is_empty());
    assert_eq!(staged(drive), 0);
}

#[tokio::test(flavor = "multi_thread")]
async fn an_upload_the_app_was_killed_in_starts_over() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    // A new file and a new version of one; killed before the upload was noted here, and after.
    for (base, request) in [(None, "chunk"), (Some("v1"), "chunk"), (None, "create"), (Some("v1"), "create")] {
        let dir = tempfile::tempdir().unwrap();
        let server = start().await;
        if let Some(version) = base {
            server.put("a.txt", "as it was", version);
        }
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", base, &big("a"));
        let (drive, _) = killed_at(request, &server, drive, ino).await;
        // And once more before it tried again.
        let drive = restarted(&drive).await;
        let ino = Drive::find(&drive.tree(), "a.txt").unwrap();
        upload(&drive, ino).await;
        assert_arrived(&server, &drive, ino, "a.txt", &big("a"));
        assert_eq!(cancels(&server).len(), 1);
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn an_upload_that_arrived_before_the_app_was_killed_is_no_conflict() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for named in [true, false] {
        for (base, text) in [(Some("v1"), big("a")), (None, "a".into()), (Some("v1"), "a".into())] {
            let dir = tempfile::tempdir().unwrap();
            let server = FakeServer::start().await;
            server.lock().named = named;
            if let Some(version) = base {
                server.put("a.txt", "as it was", version);
            }
            let drive = drive(&server.url, dir.path()).await;
            let ino = changed(&drive, "a.txt", base, &text);
            let (drive, ino) = killed_at("info", &server, drive, ino).await;
            assert!(server.content("a.txt").as_deref() == Some(&text));
            // (Too big to be compared: it goes over the version that arrived.)
            for _ in 0..2 {
                upload(&drive, ino).await;
                if drive.tree().nodes[&ino].change.is_none() {
                    break;
                }
            }
            assert_arrived(&server, &drive, ino, "a.txt", &text);
        }
    }
}

/// Which file a new one became is not known then: one of another device at that name, even with
/// the version that arrived (a copy on the server has it too), is never written over.
#[tokio::test(flavor = "multi_thread")]
async fn a_new_file_the_app_was_killed_in_goes_over_no_other_file() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    let ino = changed(&drive, "a.txt", None, &big("a"));
    let (drive, ino) = killed_at("info", &server, drive, ino).await;
    server.lock().files.get_mut("a.txt").unwrap().id = "copy".to_string();
    for _ in 0..2 {
        upload(&drive, ino).await;
    }
    let files = server.lock().files.keys().cloned().collect::<Vec<_>>();
    assert_eq!(files.len(), 2, "{files:?}");
    let inner = server.lock();
    assert_eq!(inner.files["a.txt"].id, "copy");
}

/// A change that was open when the app was killed goes to one conflict copy.
#[tokio::test(flavor = "multi_thread")]
async fn a_conflict_copy_the_app_was_killed_in_is_made_once() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for request in ["create", "chunk", "info"] {
        let dir = tempfile::tempdir().unwrap();
        let server = start().await;
        server.put("a.txt", "as it was", "v1");
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", Some("v1"), "mine");
        if let Some(node) = drive.tree().nodes.get_mut(&ino) {
            node.writers = 1;
            node.change.as_mut().unwrap().recovered = true;
        }
        let (drive, ino) = killed_at(request, &server, drive, ino).await;
        upload(&drive, ino).await;
        assert_eq!(server.content("a.txt").as_deref(), Some("as it was"), "{request}");
        assert_eq!(server.lock().files.values().filter(|file| file.content == "mine").count(), 1, "{request}");
        assert!(drive.tree().nodes[&ino].change.is_none(), "{request}");
        assert_eq!(server.finished().len(), 2, "{request}");
        assert_eq!(server.lock().files.len(), 2, "nothing unfinished, {request}");
        assert!(sessions(&drive).is_empty(), "{request}");
        assert_eq!(staged(&drive), 0, "{request}");
    }
}

/// A leftover of an upload does not stay behind after a rename here.
#[tokio::test(flavor = "multi_thread")]
async fn a_file_renamed_after_the_app_was_killed_leaves_nothing_behind() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for request in ["chunk", "create"] {
        let dir = tempfile::tempdir().unwrap();
        let server = start().await;
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", None, "mine");
        let (drive, ino) = killed_at(request, &server, drive, ino).await;
        drive.rename(ROOT, "a.txt", ROOT, "b.txt", false, || false).await.unwrap();
        upload(&drive, ino).await;
        assert_arrived(&server, &drive, ino, "b.txt", "mine");
    }
}

/// The connection is cut while a file uploads (no restart): the next try takes the begun upload
/// back, it is not refused as someone else's.
#[tokio::test(flavor = "multi_thread")]
async fn an_upload_that_was_cut_off_starts_over() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for base in [None, Some("v1")] {
        let dir = tempfile::tempdir().unwrap();
        let server = start().await;
        if let Some(version) = base {
            server.put("a.txt", "as it was", version);
        }
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", base, &big("a"));
        cut_at("chunk", &server, &drive, ino).await;
        // Not reachable yet: nothing is begun, nothing forgotten.
        server.lock().down.extend(["info", "cancel"]);
        upload(&drive, ino).await;
        assert_eq!(sessions(&drive).len(), 1);
        assert_eq!(server.count("create"), 1);
        server.lock().down.clear();
        upload(&drive, ino).await;
        assert!(server.content("a.txt") == Some(big("a")));
        assert_eq!(server.finished(), ["a.txt"]);
        assert!(sessions(&drive).is_empty());
    }
}

/// The server began an upload and its answer got lost, while the app runs on.
#[tokio::test(flavor = "multi_thread")]
async fn an_upload_whose_begin_was_not_answered_starts_over() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for base in [None, Some("v1")] {
        let dir = tempfile::tempdir().unwrap();
        let server = start().await;
        if let Some(version) = base {
            server.put("a.txt", "as it was", version);
        }
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", base, &big("a"));
        server.lock().lost.insert("create");
        upload(&drive, ino).await;
        assert!(drive.tree().nodes[&ino].change.as_ref().unwrap().failed.is_some());
        let id = sessions(&drive)[0].session_id().to_string();
        server.lock().lost.clear();
        upload(&drive, ino).await;
        assert_arrived(&server, &drive, ino, "a.txt", &big("a"));
        assert_eq!(cancels(&server), [format!("cancel {id}")]);
    }
    // The same for a conflict copy.
    let dir = tempfile::tempdir().unwrap();
    let server = start().await;
    server.put("a.txt", "theirs", "v2");
    let drive = drive(&server.url, dir.path()).await;
    let ino = changed(&drive, "a.txt", Some("v1"), "mine");
    drive.tree().nodes.get_mut(&ino).unwrap().change.as_mut().unwrap().recovered = true;
    server.lock().lost.insert("create");
    upload(&drive, ino).await;
    server.lock().lost.clear();
    upload(&drive, ino).await;
    assert_eq!(server.finished().len(), 2);
    assert_eq!(server.lock().files.len(), 2);
    assert!(drive.tree().nodes[&ino].change.is_none());
    assert!(sessions(&drive).is_empty());
}

/// Nothing of what another device uploads is ever cancelled: not after the app was killed before
/// it asked the server for anything, nor after a request that never reached the server.
#[tokio::test(flavor = "multi_thread")]
async fn the_upload_of_another_device_goes_on() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for named in [true, false] {
        for base in [None, Some("v1")] {
            for (killed, restarts) in [(true, 1), (true, 2), (false, 1)] {
                let dir = tempfile::tempdir().unwrap();
                let server = FakeServer::start().await;
                server.lock().named = named;
                if let Some(version) = base {
                    server.put("a.txt", "as it was", version);
                }
                let mut drive = drive(&server.url, dir.path()).await;
                let mut ino = changed(&drive, "a.txt", base, "mine");
                drive.persist_change(ino).unwrap();
                if killed {
                    let key = drive.tree().nodes[&ino].change.as_ref().unwrap().cell.key();
                    let staging = dir.path().join("staging");
                    std::fs::create_dir_all(&staging).unwrap();
                    std::fs::write(staging.join(format!("{key}.{}", uuid::Uuid::new_v4().simple())), "mi").unwrap();
                    for _ in 0..restarts {
                        drive = restarted(&drive).await;
                    }
                    ino = Drive::find(&drive.tree(), "a.txt").unwrap();
                } else {
                    server.lock().down.insert("create");
                    upload(&drive, ino).await;
                    server.lock().down.clear();
                }
                match base {
                    None => server.put_unfinished("a.txt", "other", 4),
                    Some(_) => server.lock().files.get_mut("a.txt").unwrap().session = Some("other".into()),
                }
                upload(&drive, ino).await;
                assert!(!cancels(&server).contains(&"cancel other".to_string()));
                assert_eq!(server.lock().files["a.txt"].session.as_deref(), Some("other"));
                assert!(sessions(&drive).is_empty());
            }
        }
    }
}

/// Nor an upload of another device to a conflict copy this PC made before it was killed.
#[tokio::test(flavor = "multi_thread")]
async fn the_upload_of_another_device_to_a_conflict_copy_goes_on() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = start().await;
    server.put("a.txt", "as it was", "v1");
    let drive = drive(&server.url, dir.path()).await;
    let ino = changed(&drive, "a.txt", Some("v1"), &big("m"));
    if let Some(node) = drive.tree().nodes.get_mut(&ino) {
        node.writers = 1;
        node.change.as_mut().unwrap().recovered = true;
    }
    let (drive, ino) = killed_at("info", &server, drive, ino).await;
    let copy = server.finished().into_iter().find(|name| name != "a.txt").unwrap();
    server.lock().files.get_mut(&copy).unwrap().session = Some("other".into());
    upload(&drive, ino).await;
    assert!(!cancels(&server).contains(&"cancel other".to_string()));
    assert_eq!(server.lock().files[&copy].session.as_deref(), Some("other"));
}

/// An older server chooses the id itself, and refuses to cancel one it does not know: the upload
/// goes on as it did with it (a new file: as a conflict copy), it does not wait for ever.
#[tokio::test(flavor = "multi_thread")]
async fn an_older_server_keeps_no_upload_waiting() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for locked in [false, true] {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        server.lock().locked = locked;
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", None, "mine");
        server.lock().lost.insert("create");
        upload(&drive, ino).await;
        server.lock().lost.clear();
        upload(&drive, ino).await;
        assert!(drive.tree().nodes[&ino].change.is_none());
        assert!(server.lock().files.values().any(|file| file.content == "mine"));
        assert!(sessions(&drive).is_empty());
    }
}
