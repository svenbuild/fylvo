//! Fylvo: server events and cut files with a real mount and a real server (see `e2e.rs`).

use super::*;
use crate::vfs::drive::Drive;
use cloudreve_api::models::explorer::{DeleteFileService, MoveFileService};

/// A client as the app has it: with the id the server knows its event subscription by.
pub(super) async fn client(server: &Server) -> Arc<Client> {
    let mut config = ClientConfig::new(server.url.clone()).with_client_id(uuid::Uuid::new_v4().to_string());
    config.hide_own_uploads = true;
    let client = Client::new(config);
    client.set_tokens(server.access_token.clone(), server.refresh_token.clone()).await;
    Arc::new(client)
}

async fn mount_with_events(setup: &Setup) -> (Arc<VirtualDrive>, PathBuf) {
    let mounted = mount(setup, client(&setup.server).await, &setup.server.url).await;
    // Until the server has the subscription.
    tokio::time::sleep(Duration::from_secs(3)).await;
    mounted
}

async fn names(folder: &Path) -> Vec<String> {
    let folder = folder.to_path_buf();
    let mut names: Vec<String> = fs(move || {
        std::fs::read_dir(folder).unwrap().map(|e| e.unwrap().file_name().to_string_lossy().to_string()).collect()
    })
    .await;
    names.sort();
    names
}

/// The server waits 5 s for more before it tells of a change; without events it takes 60 s.
async fn shows_soon(what: &str, folder: &Path, expected: &[&str]) {
    let started = Instant::now();
    while names(folder).await != expected {
        assert!(started.elapsed() < Duration::from_secs(20), "{what}: {:?}", names(folder).await);
        tokio::time::sleep(Duration::from_millis(250)).await;
    }
    println!("{what}: {:?}", started.elapsed());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore]
async fn changes_on_the_server_show_soon() {
    let setup = setup().await;
    let server = &setup.server;
    server.folder("B%C3%BCro%20100%25").await.unwrap();
    server.folder("Other").await.unwrap();
    let old = server.upload("B%C3%BCro%20100%25/old.txt", "old", None).await.unwrap();
    let (drive, mnt) = mount_with_events(&setup).await;
    let folder = mnt.join("Büro 100%");
    assert_eq!(names(&folder).await, ["old.txt"]);
    assert!(names(&mnt.join("Other")).await.is_empty());

    server.upload("B%C3%BCro%20100%25/%C3%A4%20%231.txt", "new", None).await.unwrap();
    shows_soon("new file", &folder, &["old.txt", "ä #1.txt"]).await;
    server.rename("B%C3%BCro%20100%25/%C3%A4%20%231.txt", "b.txt").await.unwrap();
    shows_soon("rename", &folder, &["b.txt", "old.txt"]).await;
    let uris = vec![server.uri("B%C3%BCro%20100%25/b.txt")];
    server.client.move_files(&MoveFileService { uris, dst: server.uri("Other"), copy: None, ids: None }).await.unwrap();
    shows_soon("move (from)", &folder, &["old.txt"]).await;
    shows_soon("move (to)", &mnt.join("Other"), &["b.txt"]).await;
    server.upload("B%C3%BCro%20100%25/old.txt", "another version", old.as_deref()).await.unwrap();
    let started = Instant::now();
    loop {
        let file = folder.join("old.txt");
        if fs(move || std::fs::read_to_string(file).unwrap()).await == "another version" {
            break;
        }
        assert!(started.elapsed() < Duration::from_secs(20), "new version");
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    let uris = vec![server.uri("B%C3%BCro%20100%25/old.txt")];
    server.client.delete_files(&DeleteFileService { uris, unlink: None, skip_soft_delete: None, ids: None }).await.unwrap();
    shows_soon("deletion", &folder, &[]).await;
    server.folder("New folder").await.unwrap();
    shows_soon("new folder", &mnt, &["Büro 100%", "New folder", "Other"]).await;
    drive.stop();
}

fn generation(drive: &VirtualDrive, path: &str) -> u64 {
    let tree = drive.drive.tree();
    tree.nodes[&Drive::find(&tree, path).unwrap()].generation
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore]
async fn own_uploads_are_not_reported_back() {
    let setup = setup().await;
    let server = &setup.server;
    server.folder("docs").await.unwrap();
    let (drive, mnt) = mount_with_events(&setup).await;
    assert!(names(&mnt.join("docs")).await.is_empty());
    for text in ["first", "second version"] {
        let file = mnt.join("docs/mine.txt");
        fs(move || std::fs::write(file, text).unwrap()).await;
        wait_for("own file on the server", || async {
            server_bytes(server, "docs/mine.txt").await.as_deref() == Some(text.as_bytes()) && drive.status().changes_waiting == 0
        })
        .await;
        let before = generation(&drive, "docs");
        tokio::time::sleep(Duration::from_secs(8)).await;
        assert_eq!(generation(&drive, "docs"), before, "an event for an own upload");
    }
    // The same for what others do, so this can tell.
    let before = generation(&drive, "docs");
    server.upload("docs/theirs.txt", "theirs", None).await.unwrap();
    tokio::time::sleep(Duration::from_secs(8)).await;
    assert!(generation(&drive, "docs") > before);

    // A file moved into an offline folder is loaded without an event.
    server.upload("loose.txt", "to be kept", None).await.unwrap();
    shows_soon("loose.txt", &mnt, &["docs", "loose.txt"]).await;
    drive.pin("docs").unwrap();
    let kept = "second version".len() as u64 + "theirs".len() as u64;
    wait_for("pinned", || async { drive.status().pinned_bytes == kept }).await;
    let from = mnt.join("loose.txt");
    let to = mnt.join("docs/loose.txt");
    fs(move || std::fs::rename(from, to).unwrap()).await;
    wait_for("moved into the offline folder", || async { drive.status().pinned_bytes == kept + 10 }).await;
    drive.stop();
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore]
async fn a_file_cut_before_it_was_read_is_uploaded() {
    let setup = setup().await;
    let server = &setup.server;
    let text = pattern(3 * MIB);
    let cuts = [("a.bin", MIB + 1234), ("b.bin", 2 * MIB), ("c.bin", 10), ("d.bin", 0)];
    for (name, _) in cuts {
        server.upload(name, &text, None).await.unwrap();
    }
    let (drive, mnt) = mount(&setup, server.client.clone(), &server.url).await;
    for (name, cut) in cuts {
        let file = mnt.join(name);
        fs(move || {
            let file = std::fs::OpenOptions::new().write(true).open(file).unwrap();
            file.set_len(cut as u64).unwrap();
        })
        .await;
    }
    for (name, cut) in cuts {
        wait_for(name, || async { server_bytes(server, name).await.is_some_and(|b| b == text.as_bytes()[..cut]) }).await;
    }
    // Cut, and then longer again with something else behind it, also by its name only.
    let file = mnt.join("a.bin");
    fs(move || {
        let path = std::ffi::CString::new(file.to_str().unwrap()).unwrap();
        assert_eq!(unsafe { libc::truncate(path.as_ptr(), 1000) }, 0);
        let mut file = std::fs::OpenOptions::new().append(true).open(file).unwrap();
        file.write_all(b"behind").unwrap();
    })
    .await;
    wait_for("cut and written", || async {
        server_bytes(server, "a.bin").await.is_some_and(|b| b[..1000] == text.as_bytes()[..1000] && &b[1000..] == b"behind")
    })
    .await;
    assert_eq!(server_names(server, "").await.len(), cuts.len(), "no conflict copy");
    drive.stop();
}
