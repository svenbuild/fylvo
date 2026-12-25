//! Fylvo: what is there after the app was killed or the disk failed at a bad moment, against `fake_server.rs`.
//! Zeros in place of the content would go to the server with the next change of the file.

use super::super::chunks::CHUNK;
use super::super::store::ContentRow;
use super::tests::{changed, drive};
use super::*;
use crate::tasks::fake_server::FakeServer;

const SIZE: usize = 3 * CHUNK as usize;

fn text() -> String {
    (0..SIZE).map(|i| (b'a' + (i % 26) as u8) as char).collect()
}

/// A drive on `dir` that knows `a.txt` of the server, and the file. Another one on the same folder is as after a kill.
async fn start(server: &FakeServer, dir: &std::path::Path) -> (Arc<Drive>, u64) {
    let drive = drive(&server.url, dir).await;
    restore(&drive);
    drive.refresh_now(ROOT).await.unwrap();
    let ino = Drive::find(&drive.tree(), "a.txt").unwrap();
    (drive, ino)
}

/// The same with a file only this computer has.
async fn again(server: &FakeServer, dir: &std::path::Path) -> (Arc<Drive>, u64) {
    let drive = drive(&server.url, dir).await;
    restore(&drive);
    let ino = Drive::find(&drive.tree(), "a.txt").expect("the file is gone");
    (drive, ino)
}

async fn read(drive: &Arc<Drive>, ino: u64, offset: u64) -> Result<Vec<u8>, Errno> {
    let (fh, _) = drive.open(ino, false, false, false)?;
    let (_, cell, _) = drive.handle_cell(fh)?;
    let data = if drive.read_needs(&cell, offset, 1000) {
        drive.read(ino, cell, offset, 1000, false).await
    } else {
        cell.read_at(offset, 1000).map_err(Errno::from)
    };
    drive.release(fh);
    data
}

#[tokio::test(flavor = "multi_thread")]
async fn a_file_cut_right_before_the_kill_is_cut() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    for cut in [0, SIZE / 2] {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        server.put("a.txt", &text(), "v1");
        let (first, ino) = start(&server, dir.path()).await;
        // The first and the last part are loaded.
        read(&first, ino, 0).await.unwrap();
        read(&first, ino, SIZE as u64 - 1000).await.unwrap();
        // The change is recorded, the file is cut, and the new length is not recorded any more.
        first.setattr(ino, Some(SIZE as u64), None, None).await.unwrap();
        let cell = first.tree().nodes[&ino].change.as_ref().unwrap().cell.clone();
        cell.file.set_len(cut as u64).unwrap();

        let (next, ino) = start(&server, dir.path()).await;
        assert_eq!(next.getattr(ino).unwrap().size, cut as u64);
        upload(&next, ino).await;
        assert!(server.content("a.txt").unwrap() == text()[..cut], "cut at {cut}: other content on the server");
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn an_uploaded_file_evicted_before_it_is_recorded_is_loaded_again() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let first = drive(&server.url, dir.path()).await;
    first.refresh_now(ROOT).await.unwrap();
    let ino = changed(&first, "a.txt", None, &text()[..SIZE / 2]);
    first.persist_change(ino).unwrap();
    // Another file is being recorded meanwhile (by another thread: a lock is not held over an `await`).
    let (locked, is_locked) = std::sync::mpsc::channel();
    let (go_on, ended) = std::sync::mpsc::channel::<()>();
    std::thread::spawn({
        let first = first.clone();
        move || {
            let _busy = first.persist_lock.lock().unwrap();
            locked.send(()).unwrap();
            let _ = ended.recv();
        }
    });
    is_locked.recv().unwrap();
    let uploading = tokio::spawn({
        let first = first.clone();
        async move { upload(&first, ino).await }
    });
    let begun = Instant::now();
    while first.tree().nodes[&ino].change.is_some() {
        assert!(begun.elapsed() < Duration::from_secs(20));
        // Not the sleep of tokio: the upload may block the thread that keeps its time.
        std::thread::sleep(Duration::from_millis(5));
    }
    let key = first.contents.all().pop().unwrap().key();
    assert!(first.evict(&key).is_some());
    drop(go_on);
    uploading.await.unwrap();
    assert!(first.store.load_contents().unwrap().is_empty());
    assert!(first.store.load_changes().unwrap().is_empty());
    let (fh, _) = first.open(ino, false, false, false).unwrap();
    first.release(fh);

    let (next, ino) = start(&server, dir.path()).await;
    assert!(read(&next, ino, 0).await.unwrap() == text().as_bytes()[..1000]);
}

/// A file without a record is removed at the next start, a record without its file counts for the next empty copy.
#[tokio::test(flavor = "multi_thread")]
async fn the_record_of_an_evicted_file_goes_first() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", &text(), "v1");
    let (drive, ino) = start(&server, dir.path()).await;
    read(&drive, ino, 0).await.unwrap();
    let key = drive.contents.all().pop().unwrap().key();
    // The record cannot go yet.
    let (go_on, ended) = std::sync::mpsc::channel::<()>();
    let (locked, is_locked) = std::sync::mpsc::channel();
    let holding = std::thread::spawn({
        let drive = drive.clone();
        move || {
            drive.store.hold(|| {
                locked.send(()).unwrap();
                let _ = ended.recv();
            })
        }
    });
    is_locked.recv().unwrap();
    let evicting = std::thread::spawn({
        let (drive, key) = (drive.clone(), key.clone());
        move || drive.evict(&key)
    });
    std::thread::sleep(Duration::from_millis(300));
    let there = drive.contents.get(&key).is_some();
    drop(go_on);
    holding.join().unwrap();
    assert!(evicting.join().unwrap().is_some());
    assert!(there, "the file went before its record");
    assert!(drive.contents.get(&key).is_none());
    assert!(drive.store.load_contents().unwrap().is_empty());
}

#[tokio::test(flavor = "multi_thread")]
async fn free_up_space_leaves_a_change_and_its_record() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    let ino = changed(&drive, "a.txt", None, "mine");
    drive.persist_change(ino).unwrap();
    let cell = drive.contents.all().pop().unwrap();
    // Also if it cannot be recorded again.
    cell.lose();
    assert!(drive.evict(&cell.key()).is_none());
    assert_eq!(drive.store.load_contents().unwrap().len(), 1);
    let (next, ino) = again(&server, dir.path()).await;
    assert!(read(&next, ino, 0).await.unwrap() == b"mine");
}

/// The place of the cached file is a device that takes every byte and cannot sync.
#[tokio::test(flavor = "multi_thread")]
async fn nothing_counts_as_loaded_that_the_disk_did_not_take() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", &text(), "v1");
    let key = super::super::content::clean_key("id-a.txt", "v1");
    let first = drive(&server.url, dir.path()).await;
    std::os::unix::fs::symlink("/dev/null", dir.path().join("content").join(&key)).unwrap();
    let row = ContentRow {
        key,
        file_id: "id-a.txt".into(),
        version: "v1".into(),
        remote_len: SIZE as i64,
        chunks: Vec::new(),
        last_used: 0,
        changed: 0,
        path: "a.txt".into(),
    };
    first.store.save_content(&row).unwrap();
    let (drive, ino) = start(&server, dir.path()).await;
    let _ = read(&drive, ino, 0).await;
    assert!(drive.store.load_contents().unwrap().iter().all(|row| row.chunks.iter().all(|byte| *byte == 0)));
}

#[tokio::test(flavor = "multi_thread")]
async fn an_uploaded_file_the_disk_did_not_take_is_loaded_again() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let first = drive(&server.url, dir.path()).await;
    first.refresh_now(ROOT).await.unwrap();
    let ino = changed(&first, "a.txt", None, &text()[..SIZE / 2]);
    let cell = first.tree().nodes[&ino].change.as_ref().unwrap().cell.clone();
    cell.lose();
    first.persist_change(ino).unwrap();
    upload(&first, ino).await;
    assert!(first.store.load_changes().unwrap().is_empty());
    // Closed after a read: a second chance to record it.
    assert!(read(&first, ino, 0).await.unwrap() == text().as_bytes()[..1000]);
    assert!(first.store.load_contents().unwrap().is_empty());

    let (next, ino) = start(&server, dir.path()).await;
    assert!(read(&next, ino, 0).await.unwrap() == text().as_bytes()[..1000]);
    assert_eq!(server.count("raw"), 1);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_change_that_was_synced_survives_a_power_cut() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let first = drive(&server.url, dir.path()).await;
    first.refresh_now(ROOT).await.unwrap();
    let (_, fh) = first.create(ROOT, "a.txt").await.unwrap();
    let (ino, cell, _) = first.handle_cell(fh).unwrap();
    first.write(ino, cell, 0, b"mine".to_vec(), || false).await.unwrap();
    first.fsync(ino, fh).unwrap();
    // What sqlite did not bring to the disk is gone: its log.
    let after = tempfile::tempdir().unwrap();
    std::fs::copy(dir.path().join("index.db"), after.path().join("index.db")).unwrap();
    std::fs::create_dir(after.path().join("content")).unwrap();
    for file in std::fs::read_dir(dir.path().join("content")).unwrap().flatten() {
        std::fs::copy(file.path(), after.path().join("content").join(file.file_name())).unwrap();
    }
    let (next, ino) = again(&server, after.path()).await;
    assert!(read(&next, ino, 0).await.unwrap() == b"mine");
}

#[tokio::test(flavor = "multi_thread")]
#[ignore = "waits 30 seconds"]
async fn a_server_that_never_gives_the_address_does_not_block_the_file() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", &text(), "v1");
    let (drive, ino) = start(&server, dir.path()).await;
    server.lock().stuck.insert("url");
    let reading = tokio::spawn({
        let drive = drive.clone();
        async move { read(&drive, ino, 0).await }
    });
    while server.count("url") == 0 {
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
    tokio::time::sleep(Duration::from_millis(100)).await;
    server.lock().stuck.clear();
    let data = tokio::time::timeout(Duration::from_secs(45), reading).await.expect("it waits for ever").unwrap().unwrap();
    assert!(data == text().as_bytes()[..1000]);
}
