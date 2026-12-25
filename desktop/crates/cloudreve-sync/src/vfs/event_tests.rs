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

async fn until(what: &str, done: impl Fn() -> bool) {
    let waiting = async {
        while !done() {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    };
    tokio::time::timeout(Duration::from_secs(20), waiting).await.unwrap_or_else(|_| panic!("no {what}"));
}

async fn requests(server: &FakeServer, kind: &str, count: usize) {
    until("requests", || server.count(kind) >= count).await;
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

/// The next look into a folder that was shown before has what the event told of, however many
/// events come: one listing at once and one after the pause.
#[tokio::test(flavor = "multi_thread")]
async fn a_folder_that_was_shown_is_listed_again_after_an_event() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    let (changed, folders) = tokio::sync::mpsc::unbounded_channel();
    tokio::spawn(crate::vfs::reload(drive.clone(), folders));
    let tell = |name: &str| {
        server.put(name, "x", "v1");
        for folder in crate::vfs::changed_on_server(&drive, &[event(&format!("/{name}"), ""), event("/y.txt", "")]) {
            changed.send(folder).unwrap();
        }
    };
    let settled = async || {
        until("listing", || is_fresh(&drive)).await;
        tokio::time::sleep(Duration::from_millis(50)).await;
    };
    // Never shown: nobody asked for it.
    tell("a.txt");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(server.count("list"), 0);

    drive.refresh_now(ROOT).await.unwrap();
    tell("b.txt");
    settled().await;
    assert!(shown(&drive, "b.txt").is_some());
    assert_eq!(server.count("list"), 2);

    server.lock().held.insert("list");
    tell("c.txt");
    requests(&server, "list", 3).await;
    for i in 0..50 {
        tell(&format!("d{i}.txt"));
    }
    server.lock().held.clear();
    settled().await;
    assert!(shown(&drive, "d49.txt").is_some());
    assert_eq!(server.count("list"), 4);

    drive.online.store(false, Ordering::SeqCst);
    tell("e.txt");
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(server.count("list"), 4);
    assert!(!is_fresh(&drive), "asked for at the next look");
}

/// Neither a server that answers with errors nor events in a row lead to a request per event.
#[tokio::test(flavor = "multi_thread")]
async fn many_events_lead_to_few_listings() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let (changed, folders) = tokio::sync::mpsc::unbounded_channel();
    tokio::spawn(crate::vfs::reload(drive.clone(), folders));
    let tell = || {
        // Not taken for offline because of the errors.
        drive.online.store(true, Ordering::SeqCst);
        told(&drive, "/a.txt");
        changed.send(ROOT).unwrap();
    };
    server.lock().down.insert("list");
    let begun = Instant::now();
    for _ in 0..50 {
        tell();
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    // One at once, one after the pause and then none without an event.
    requests(&server, "list", 3).await;
    assert!(begun.elapsed() >= crate::vfs::RELOAD_PAUSE);
    tokio::time::sleep(crate::vfs::RELOAD_PAUSE + Duration::from_millis(500)).await;
    assert_eq!(server.count("list"), 3);

    // The change of the last event is not missed.
    server.lock().down.clear();
    for _ in 0..50 {
        tell();
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    server.put("a.txt", "x", "v1");
    tell();
    until("a.txt", || shown(&drive, "a.txt").is_some()).await;
    assert_eq!(server.count("list"), 5);
}

/// Events without a break do not keep a listing waiting.
#[tokio::test(flavor = "multi_thread")]
async fn a_folder_is_listed_while_events_keep_coming() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let (changed, folders) = tokio::sync::mpsc::unbounded_channel();
    tokio::spawn(crate::vfs::reload(drive.clone(), folders));
    told(&drive, "/a.txt");
    let (listed, begun) = (server.clone(), Instant::now());
    let events = std::thread::spawn(move || {
        while listed.count("list") < 2 && begun.elapsed() < Duration::from_secs(2) {
            (0..1000).for_each(|_| changed.send(ROOT).unwrap());
        }
        listed.count("list")
    });
    assert_eq!(tokio::task::spawn_blocking(|| events.join().unwrap()).await.unwrap(), 2);
}

/// A listing that a local change made useless is asked for again, without another event.
#[tokio::test(flavor = "multi_thread")]
async fn a_listing_that_was_not_applied_is_asked_for_again() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let (sender, folders) = tokio::sync::mpsc::unbounded_channel();
    tokio::spawn(crate::vfs::reload(drive.clone(), folders));
    server.put("a.txt", "x", "v1");
    told(&drive, "/a.txt");
    server.lock().held.insert("list");
    sender.send(ROOT).unwrap();
    requests(&server, "list", 2).await;
    changed(&drive, "mine.txt", None, "mine");
    let begun = Instant::now();
    server.lock().held.clear();
    until("a.txt", || shown(&drive, "a.txt").is_some()).await;
    assert!(begun.elapsed() + Duration::from_millis(100) >= crate::vfs::RELOAD_PAUSE);
    assert_eq!(server.count("list"), 3);
}

/// Known from an earlier start only: the next look does not show the old listing first.
#[tokio::test(flavor = "multi_thread")]
async fn a_stored_folder_is_listed_again_after_an_event() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    drive(&server.url, dir.path()).await.refresh_now(ROOT).await.unwrap();
    let drive = drive(&server.url, dir.path()).await;
    server.put("a.txt", "x", "v1");
    told(&drive, "/a.txt");
    drive.reload(ROOT).await;
    assert!(drive.readdir_now(ROOT).unwrap().iter().any(|(_, _, name)| name == "a.txt"));
    assert_eq!(server.count("list"), 2);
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
    // Nor is a name said to be missing (an old folder is also asked for in the background).
    assert_eq!(drive.lookup(ROOT, "none.txt", false).await.unwrap_err(), Errno::EBUSY);
    assert!(server.count("list") <= 8);
    server.lock().on_list = None;
    drive.refresh_now(ROOT).await.unwrap();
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
        node.settled = Some((BootTime::now(), None));
    }
    server.put("a.txt", "theirs", "v3");
    drive.refresh_now(ROOT).await.unwrap();
    assert_eq!(drive.tree().nodes[&ino].remote.as_ref().unwrap().version, "v3");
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

/// As if `age` had passed since every listing.
fn age(drive: &Drive, age: Duration) {
    for listing in drive.tree().nodes.values_mut().filter_map(|node| node.listing.as_mut()) {
        listing.fresh_at = listing.fresh_at.map(|at| at - age);
    }
}

/// All that was asked for in the background is there.
async fn settled(drive: &Drive) {
    until("rest", || drive.refreshing.lock().unwrap().is_empty()).await;
}

/// What a program does that scans the whole drive, and looks for `names` in every folder.
/// Returns the listings it made.
async fn walk_for(server: &FakeServer, drive: &Arc<Drive>, names: &[&str]) -> usize {
    let before = server.count("list");
    let mut folders = vec![ROOT];
    while let Some(folder) = folders.pop() {
        for name in names {
            assert_eq!(drive.lookup(folder, name, false).await.unwrap_err(), Errno::ENOENT);
        }
        for (ino, kind, _) in drive.readdir(folder, false).await.unwrap() {
            if kind == fuser::FileType::Directory {
                folders.push(ino);
            }
        }
    }
    settled(drive).await;
    server.count("list") - before
}

async fn walk(server: &FakeServer, drive: &Arc<Drive>) -> usize {
    walk_for(server, drive, &[]).await
}

/// 10 folders of 10 folders each: with the top folder this many listings.
const ALL: usize = 111;

async fn server_with_folders() -> FakeServer {
    let server = FakeServer::start().await;
    for a in 0..10 {
        server.put_folder(&a.to_string());
        for b in 0..10 {
            server.put_folder(&format!("{a}/{b}"));
        }
    }
    server
}

/// A drive that hears events, walked once.
async fn walked_drive(dir: &std::path::Path) -> (FakeServer, Arc<Drive>) {
    let server = server_with_folders().await;
    server.lock().top_id = Some("top".into());
    let drive = drive(&server.url, dir).await;
    let (changed, _) = tokio::sync::mpsc::unbounded_channel();
    tokio::spawn(crate::vfs::events(drive.clone(), changed));
    until("stream", || drive.hears_events()).await;
    walk(&server, &drive).await;
    (server, drive)
}

fn send(server: &FakeServer, kind: &str, from: &str) {
    let data = serde_json::json!({ "type": kind, "file_id": "x", "from": from, "to": "" });
    let event = axum::response::sse::Event::default().event("event").data(data.to_string());
    server.lock().streams.last().unwrap().send(event).unwrap();
}

fn is_old(drive: &Drive, ino: u64) -> bool {
    drive.tree().nodes[&ino].listing.as_ref().unwrap().fresh_at.is_none()
}

/// As if the last sign of the event stream was `age` ago. The next comes when `silent` ends.
/// Only for tests with one thread: there the drive is done with an event once its effect shows.
async fn silent_for(server: &FakeServer, drive: &Drive, age: Duration) {
    server.lock().silent = true;
    // Nothing comes after this one.
    assert!(!is_old(drive, ROOT));
    send(server, "modify", "/last");
    until("last event", || is_old(drive, ROOT)).await;
    *drive.events_heard.lock().unwrap() = Some(BootTime::now() - age);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_folder_that_did_not_change_is_not_listed_again_while_events_come() {
    let dir = tempfile::tempdir().unwrap();
    let (server, drive) = walked_drive(dir.path()).await;
    age(&drive, Duration::from_secs(120));
    assert_eq!(walk(&server, &drive).await, 1);
    assert_eq!(server.lock().log.last().unwrap(), "list ", "the top folder tells whether the drive is read-only");
    age(&drive, Duration::from_secs(15 * 60));
    assert_eq!(walk(&server, &drive).await, ALL);
}

/// Before "not found" the server is asked, once a minute per folder.
#[tokio::test(flavor = "multi_thread")]
async fn a_name_that_is_not_there_is_asked_for_after_a_minute() {
    const NAMES: [&str; 5] = [".git", ".hidden", ".directory", "desktop.ini", "HEAD"];
    let dir = tempfile::tempdir().unwrap();
    let (server, drive) = walked_drive(dir.path()).await;
    let folder = shown(&drive, "3").unwrap();
    age(&drive, Duration::from_secs(30));
    assert!(matches!(drive.lookup_now(folder, "new.txt"), Some(Err(_))));
    age(&drive, Duration::from_secs(90));
    // Its event did not come yet.
    server.put("3/new.txt", "x", "v1");
    assert!(drive.lookup_now(folder, "new.txt").is_none());
    drive.lookup(folder, "new.txt", false).await.unwrap();

    age(&drive, Duration::from_secs(120));
    let listings = walk_for(&server, &drive, &NAMES).await;
    // The top folder is also refreshed in the background.
    assert!((ALL..=ALL + 1).contains(&listings), "{listings}");
    assert_eq!(walk_for(&server, &drive, &NAMES).await, 0);
}

#[tokio::test(flavor = "multi_thread")]
async fn without_events_a_folder_is_listed_again_after_a_minute() {
    let dir = tempfile::tempdir().unwrap();
    let server = server_with_folders().await;
    let drive = drive(&server.url, dir.path()).await;
    walk(&server, &drive).await;
    age(&drive, Duration::from_secs(30));
    assert_eq!(walk(&server, &drive).await, 0);
    age(&drive, Duration::from_secs(30));
    assert_eq!(walk(&server, &drive).await, ALL);
}

/// Until a late keep-alive comes a minute counts, but the stream goes on.
#[tokio::test]
async fn a_late_keep_alive_starts_no_new_stream() {
    let dir = tempfile::tempdir().unwrap();
    let (server, drive) = walked_drive(dir.path()).await;
    silent_for(&server, &drive, Duration::from_secs(40)).await;
    assert!(!drive.hears_events());
    age(&drive, Duration::from_secs(120));
    assert_eq!(walk(&server, &drive).await, ALL);
    server.lock().silent = false;
    until("keep-alive", || drive.hears_events()).await;
    assert_eq!(server.count("events"), 1);
    assert!(!is_old(&drive, shown(&drive, "3").unwrap()));
}

/// What the server sent into a dead line is lost: nothing listed before counts.
#[tokio::test]
async fn a_silent_stream_does_not_count() {
    for standby in [false, true] {
        let dir = tempfile::tempdir().unwrap();
        let (server, drive) = walked_drive(dir.path()).await;
        if standby {
            // Something still comes after it.
            silent_for(&server, &drive, Duration::from_secs(80)).await;
        } else {
            server.lock().silent = true;
            until("end of the stream", || drive.events_heard.lock().unwrap().is_none()).await;
        }
        server.lock().silent = false;
        requests(&server, "events", 2).await;
        until("stream", || drive.hears_events()).await;
        assert_eq!(walk(&server, &drive).await, ALL);
    }
}

/// The stream belongs to the folder that was there when it began.
#[tokio::test(flavor = "multi_thread")]
async fn another_top_folder_gets_its_own_stream() {
    let dir = tempfile::tempdir().unwrap();
    let (server, drive) = walked_drive(dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    assert_eq!(server.count("events"), 1);
    server.lock().top_id = Some("another".into());
    drive.refresh_now(ROOT).await.unwrap();
    assert!(is_old(&drive, shown(&drive, "3/4").unwrap()));
    requests(&server, "events", 2).await;
    until("stream", || drive.hears_events()).await;
    drive.refresh_now(ROOT).await.unwrap();
    assert!(drive.hears_events());
    assert_eq!(server.count("events"), 2);
}

/// Also what is below a folder: another one may have taken its place.
#[tokio::test(flavor = "multi_thread")]
async fn what_another_device_did_is_found_at_once() {
    let dir = tempfile::tempdir().unwrap();
    let (server, drive) = walked_drive(dir.path()).await;
    let (folder, below) = (shown(&drive, "3").unwrap(), shown(&drive, "3/4").unwrap());
    server.put("3/new.txt", "x", "v1");
    let before = server.count("list");
    assert_eq!(drive.lookup(folder, "new.txt", false).await.unwrap_err(), Errno::ENOENT);
    assert_eq!(server.count("list"), before);
    send(&server, "create", "/3/new.txt");
    until("event", || is_old(&drive, folder)).await;
    drive.lookup(folder, "new.txt", false).await.unwrap();
    assert!(!is_old(&drive, below));
    send(&server, "modify", "/3");
    until("event", || is_old(&drive, below)).await;
    assert!(!is_old(&drive, shown(&drive, "5/4").unwrap()));
}

/// An event that names a folder by the path it had before this drive renamed it.
#[tokio::test(flavor = "multi_thread")]
async fn an_event_for_the_old_path_of_a_renamed_folder_is_not_missed() {
    let dir = tempfile::tempdir().unwrap();
    let (server, drive) = walked_drive(dir.path()).await;
    server.put("3/4/new.txt", "x", "v1");
    drive.rename(ROOT, "3", ROOT, "moved", false, || false).await.unwrap();
    told(&drive, "/3/4/new.txt");
    let below = shown(&drive, "moved/4").unwrap();
    assert!(is_old(&drive, below));
    drive.lookup(below, "new.txt", false).await.unwrap();
}

/// The server does not tell the drive what it did itself, so an answer that got lost counts as
/// a change, also for a listing that is on its way.
#[tokio::test(flavor = "multi_thread")]
async fn a_folder_whose_creation_failed_is_looked_for() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    server.lock().lost.insert("mkdir");
    during_a_listing(&server, &drive, async {
        drive.mkdir(ROOT, "new", || false).await.unwrap_err();
    })
    .await;
    assert!(shown(&drive, "new").is_some());

    server.lock().lost.clear();
    // The stand-in answers no ping.
    until("probe", || !drive.is_online()).await;
    drive.online.store(true, Ordering::SeqCst);
    drive.mkdir(ROOT, "other", || false).await.unwrap();
    assert!(is_old(&drive, shown(&drive, "other").unwrap()), "an event can have come before the answer");
}

/// A file that the server no longer has at its place: its folder is old.
#[tokio::test(flavor = "multi_thread")]
async fn a_file_that_is_not_found_makes_its_folder_old() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", "text", "v1");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    server.lock().files.clear();
    drive.unlink(ROOT, "a.txt", false, || false).await.unwrap_err();
    assert!(is_old(&drive, ROOT));

    server.put("a.txt", "text", "v1");
    drive.refresh_now(ROOT).await.unwrap();
    assert!(!is_old(&drive, ROOT));
    server.lock().files.clear();
    let cell = drive.contents.clean("id-a.txt", "v1", 4, "a.txt", true).unwrap();
    drive.ensure_range(&cell, "a.txt", 0, 4).await.unwrap_err();
    assert_eq!(server.count("raw"), 0);
    assert!(is_old(&drive, ROOT));
}

/// "Not found" is only said if the server was asked and nothing changed meanwhile.
#[tokio::test(flavor = "multi_thread")]
async fn a_name_is_not_said_to_be_missing_when_the_server_could_not_be_asked() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    server.put("new.txt", "x", "v1");
    age(&drive, Duration::from_secs(120));
    // A change during the first two listings (one can be that in the background).
    let (changing, listings) = (drive.clone(), std::sync::atomic::AtomicU64::new(0));
    server.lock().on_list = Some(Box::new(move || {
        if listings.fetch_add(1, Ordering::SeqCst) < 2 {
            told(&changing, "/other.txt");
        }
    }));
    drive.lookup(ROOT, "new.txt", false).await.unwrap();
    settled(&drive).await;

    server.lock().refuse_list = Some(403);
    age(&drive, Duration::from_secs(120));
    assert_eq!(drive.lookup(ROOT, "none.txt", false).await.unwrap_err(), Errno::EACCES);
    drive.lookup(ROOT, "new.txt", false).await.unwrap();
    settled(&drive).await;

    // No connection: as offline.
    server.lock().down.insert("list");
    assert_eq!(drive.lookup(ROOT, "none.txt", false).await.unwrap_err(), Errno::ENOENT);
}

/// Only a file that is not there says something about its folder.
#[tokio::test(flavor = "multi_thread")]
async fn a_refused_download_does_not_make_the_folder_old() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", "text", "v1");
    let drive = drive(&server.url, dir.path()).await;
    let one = |code: i32| serde_json::json!({ "code": code, "msg": "refused" });
    let batch = |code: i32| serde_json::json!({ "code": 40081, "msg": "", "aggregated_error": { "a.txt": one(code) } });
    for (code, not_found) in [(404, true), (40016, true), (40077, true), (403, false), (50001, false)] {
        for answer in [one(code), batch(code)] {
            drive.refresh_now(ROOT).await.unwrap();
            server.lock().no_url = Some(answer.clone());
            let cell = drive.contents.clean("id-a.txt", "v1", 4, "a.txt", true).unwrap();
            drive.ensure_range(&cell, "a.txt", 0, 4).await.unwrap_err();
            assert_eq!(is_old(&drive, ROOT), not_found, "{answer}");
        }
    }
}

/// A file of an offline folder that goes while the folder is loaded.
#[tokio::test(flavor = "multi_thread")]
async fn a_pinned_file_that_is_gone_is_passed_over() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    server.put("a.txt", "text", "v1");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let ino = shown(&drive, "a.txt").unwrap();
    server.lock().files.clear();
    drive.refresh_now(ROOT).await.unwrap();
    assert_eq!(crate::vfs::load_file(&drive, ino).await, Ok(()));
    assert_eq!(server.count("url"), 0);
    assert!(!is_old(&drive, ROOT));
}

/// A search goes through many folders that are known from the last start. Each is asked for again in the
/// background, a program that needs an answer does not wait until all of them are done.
#[tokio::test(flavor = "multi_thread")]
async fn a_program_does_not_wait_behind_a_search() {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let names: Vec<String> = (0..40).map(|n| format!("d{n:02}")).collect();
    names.iter().for_each(|name| server.put_folder(name));
    let first = drive(&server.url, dir.path()).await;
    first.refresh_now(ROOT).await.unwrap();
    for name in &names {
        first.refresh_now(shown(&first, name).unwrap()).await.unwrap();
    }

    let drive = drive(&server.url, dir.path()).await;
    let before = server.count("list");
    server.lock().held.insert("list");
    drive.ensure_listing(ROOT, false).await.unwrap();
    for name in &names {
        drive.ensure_listing(shown(&drive, name).unwrap(), false).await.unwrap();
    }
    requests(&server, "list", before + 4).await;
    tokio::time::sleep(Duration::from_millis(200)).await;
    let asked = |name: &str| server.lock().log[..].iter().filter(|line| **line == format!("list {name}")).count();
    let waiting = names.iter().find(|name| asked(name) == 1).unwrap();
    let looking = tokio::spawn({
        let (drive, folder) = (drive.clone(), shown(&drive, waiting).unwrap());
        async move { drive.lookup(folder, "x.txt", false).await }
    });
    until("answer while the search waits", || asked(waiting) == 2).await;
    server.lock().held.clear();
    assert_eq!(looking.await.unwrap().map(|_| ()), Err(Errno::ENOENT));
}
