//! Fylvo: uploads the app was killed in, against `fake_server.rs`.

use super::tests::{big, changed, drive, drive_with_id};
use super::*;
use crate::tasks::fake_server::FakeServer;
use crate::tasks::sync_tests_linux::inventory;

/// Upload `ino` until the server has a request `request` it does not answer, then the app is
/// killed and started again. Returns the drive and the file as they are then.
async fn killed_at(request: &'static str, server: &FakeServer, drive: Arc<Drive>, ino: u64) -> (Arc<Drive>, u64) {
    drive.persist_change(ino).unwrap();
    let name = drive.tree().path(ino).unwrap();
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
    let drive = restarted(&drive).await;
    let ino = Drive::find(&drive.tree(), &name).unwrap();
    (drive, ino)
}

async fn restarted(drive: &Drive) -> Arc<Drive> {
    let again = drive_with_id(&drive.info.instance_url, &drive.info.data_dir, drive.info.id.clone()).await;
    restore(&again);
    again
}

fn assert_arrived(server: &FakeServer, drive: &Drive, ino: u64, name: &str, text: &str) {
    assert_eq!(server.lock().files.keys().collect::<Vec<_>>(), [name], "no other file");
    assert_eq!(server.finished(), [name]);
    assert!(server.content(name).as_deref() == Some(text), "the content");
    assert!(drive.tree().nodes[&ino].change.is_none());
    assert!(inventory().upload_sessions(&drive.info.id).unwrap().is_empty());
    assert_eq!(std::fs::read_dir(drive.info.data_dir.join("staging")).unwrap().count(), 0);
}

#[tokio::test(flavor = "multi_thread")]
async fn an_upload_the_app_was_killed_in_starts_over() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    // A new file and a new version of one; killed before the upload was noted here, and after.
    for (base, request) in [(None, "chunk"), (Some("v1"), "chunk"), (None, "create"), (Some("v1"), "create")] {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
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
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn an_upload_that_arrived_before_the_app_was_killed_is_no_conflict() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for (base, text) in [(None, big("a")), (Some("v1"), big("a")), (None, "a".into()), (Some("v1"), "a".into())] {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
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

/// A change that was open when the app was killed goes to one conflict copy.
#[tokio::test(flavor = "multi_thread")]
async fn a_conflict_copy_the_app_was_killed_in_is_made_once() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for request in ["create", "chunk", "info"] {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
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
        // A copy whose address the app never noted cannot be found again.
        if request != "create" {
            assert_eq!(server.finished().len(), 2, "{request}");
            assert_eq!(server.lock().files.len(), 2, "nothing unfinished, {request}");
            assert!(inventory().upload_sessions(&drive.info.id).unwrap().is_empty(), "{request}");
        }
    }
}

/// A leftover of an upload does not keep an edit from going up, also after a rename here.
#[tokio::test(flavor = "multi_thread")]
async fn a_file_renamed_after_the_app_was_killed_leaves_nothing_behind() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    let ino = changed(&drive, "a.txt", None, "mine");
    let (drive, ino) = killed_at("chunk", &server, drive, ino).await;
    drive.rename(ROOT, "a.txt", ROOT, "b.txt", false, || false).await.unwrap();
    upload(&drive, ino).await;
    assert_arrived(&server, &drive, ino, "b.txt", "mine");
}

/// What another device is uploading right now is not cancelled.
#[tokio::test(flavor = "multi_thread")]
async fn the_upload_of_another_device_goes_on() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    let ino = changed(&drive, "a.txt", None, "mine");
    drive.persist_change(ino).unwrap();
    server.put_unfinished("a.txt", "other", 5);
    let drive = restarted(&drive).await;
    let ino = Drive::find(&drive.tree(), "a.txt").unwrap();
    upload(&drive, ino).await;
    assert_eq!(server.lock().files["a.txt"].session.as_deref(), Some("other"));
    assert!(server.lock().files.values().any(|file| file.content == "mine"), "a conflict copy");
}
