//! Fylvo: files that are open for writing when the drive stops, against `fake_server.rs`.

use super::tests::{drive, drive_with_id};
use super::*;
use crate::tasks::fake_server::FakeServer;

const HALF: usize = 1024 * 1024;

async fn restarted(drive: &Drive) -> Arc<Drive> {
    let again = drive_with_id(&drive.info.instance_url, &drive.info.data_dir, drive.info.id.clone()).await;
    restore(&again);
    again
}

/// `a.txt` of 2 MiB, opened for writing.
async fn opened(server: &FakeServer, dir: &std::path::Path) -> (Arc<Drive>, u64, u64, Arc<super::super::content::Cell>) {
    server.put("a.txt", &"s".repeat(2 * HALF), "v1");
    let drive = drive(&server.url, dir).await;
    drive.refresh_now(ROOT).await.unwrap();
    let ino = Drive::find(&drive.tree(), "a.txt").unwrap();
    let (fh, _) = drive.open(ino, true, false, false).unwrap();
    let cell = drive.handle_cell(fh).unwrap().1;
    (drive, ino, fh, cell)
}

/// A program is cut off in the middle of saving: its close after that does not make the half
/// written file a finished one.
#[tokio::test(flavor = "multi_thread")]
async fn a_file_closed_after_the_drive_stopped_stays_open_in_the_record() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let (drive, ino, fh, cell) = opened(&server, dir.path()).await;
    drive.write(ino, cell.clone(), 0, vec![b'x'; HALF], || false).await.unwrap();
    drive.stopping.store(true, Ordering::SeqCst);
    assert!(drive.write(ino, cell, HALF as u64, vec![b'x'; HALF], || false).await.is_err());
    drive.release(fh);
    // As a removal does it when it counts what was not sent.
    drive.persist_change(ino).unwrap();

    let drive = restarted(&drive).await;
    let ino = Drive::find(&drive.tree(), "a.txt").unwrap();
    assert!(drive.tree().nodes[&ino].change.as_ref().unwrap().recovered);
    upload(&drive, ino).await;
    assert!(server.content("a.txt").unwrap() == "s".repeat(2 * HALF), "the server's file");
    let copies: Vec<String> = server.finished().into_iter().filter(|name| name != "a.txt").collect();
    assert_eq!(copies.len(), 1);
    assert!(server.content(&copies[0]).unwrap() == "x".repeat(HALF) + &"s".repeat(HALF), "the copy");
}

#[tokio::test(flavor = "multi_thread")]
async fn a_file_closed_before_the_drive_stopped_is_uploaded() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let (drive, ino, fh, cell) = opened(&server, dir.path()).await;
    drive.write(ino, cell, 0, vec![b'x'; HALF], || false).await.unwrap();
    drive.release(fh);
    drive.stopping.store(true, Ordering::SeqCst);

    let drive = restarted(&drive).await;
    let ino = Drive::find(&drive.tree(), "a.txt").unwrap();
    upload(&drive, ino).await;
    assert_eq!(server.finished(), ["a.txt"]);
    assert!(server.content("a.txt").unwrap() == "x".repeat(HALF) + &"s".repeat(HALF));
}

/// A first write that is refused leaves no change that would make a copy of nothing.
#[tokio::test(flavor = "multi_thread")]
async fn a_write_refused_at_the_end_records_nothing() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let (drive, ino, fh, cell) = opened(&server, dir.path()).await;
    drive.stopping.store(true, Ordering::SeqCst);
    assert!(drive.write(ino, cell.clone(), 0, vec![b'x'; HALF], || false).await.is_err());
    assert!(drive.truncate(ino, &cell, 10).is_err());
    drive.release(fh);
    // As a removal does it when it counts what was not sent.
    let _ = drive.persist_change(ino);
    assert!(drive.store.load_changes().unwrap().is_empty());
}

/// A session row that cannot be read does not keep other files from being uploaded.
#[tokio::test(flavor = "multi_thread")]
async fn an_unreadable_upload_session_stops_no_upload() {
    use diesel::RunQueryDsl;
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    let row = format!(
        "INSERT INTO upload_sessions (id, task_id, drive_id, local_path, remote_uri, file_size, chunk_size, \
         policy_type, session_data, expires_at, created_at, updated_at) \
         VALUES ('{0}', 't', '{0}', 'p', 'u', 0, 0, 'local', '{{', 0, 0, 0)",
        drive.info.id
    );
    diesel::sql_query(row).execute(&mut drive.inventory.connection().unwrap()).unwrap();
    let ino = super::tests::changed(&drive, "a.txt", None, "mine");
    upload(&drive, ino).await;
    assert_eq!(server.content("a.txt").as_deref(), Some("mine"));
    drive.inventory.delete_upload_session(&drive.info.id).unwrap();
}
