//! Fylvo: the virtual drive end to end, a real FUSE mount against a local Fylvo server.
//!
//! Ignored by default. Needs `/dev/fuse`, `fusermount3` and the variables of
//! `tasks/server_e2e.rs`:
//! `FYLVO_E2E_URL=http://127.0.0.1:5290 FYLVO_E2E_EMAIL=... FYLVO_E2E_PASSWORD=...
//! cargo test -p cloudreve-sync vfs::e2e -- --ignored --test-threads=1`
//!
//! The tests set `HOME` to a temp folder (the drive keeps its store there), so they run alone.

use super::VirtualDrive;
use crate::inventory::InventoryDb;
use crate::tasks::server_e2e::Server;
use cloudreve_api::api::explorer::ExplorerApiExt;
use cloudreve_api::api::ExplorerApi;
use cloudreve_api::models::explorer::FileURLService;
use cloudreve_api::{Client, ClientConfig};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;

#[path = "e2e_events.rs"]
mod events;

const MIB: usize = 1024 * 1024;

/// Run blocking file system calls off the runtime (the mount is served by it).
async fn fs<T: Send + 'static>(f: impl FnOnce() -> T + Send + 'static) -> T {
    tokio::task::spawn_blocking(f).await.unwrap()
}

/// Wait up to a minute for `check`.
async fn wait_for<F, Fut>(what: &str, check: F)
where
    F: Fn() -> Fut,
    Fut: std::future::Future<Output = bool>,
{
    for _ in 0..240 {
        if check().await {
            return;
        }
        tokio::time::sleep(Duration::from_millis(250)).await;
    }
    panic!("timed out waiting for: {what}");
}

/// The bytes of the current version of `relative` on the server.
async fn server_bytes(server: &Server, relative: &str) -> Option<Vec<u8>> {
    let mut request = FileURLService::default();
    request.uris.push(server.uri(relative));
    let answer = server.client.get_file_url(&request).await.ok()?;
    let url = answer.urls.first()?.url.clone();
    Some(reqwest::get(url).await.ok()?.bytes().await.ok()?.to_vec())
}

async fn server_names(server: &Server, relative: &str) -> Vec<String> {
    let uri = if relative.is_empty() { server.root.clone() } else { server.uri(relative) };
    match server.client.list_files_all(None, &uri, 1000).await {
        Ok(page) => page.res.files.iter().map(|f| f.name.clone()).collect(),
        Err(_) => Vec::new(),
    }
}

fn pattern(len: usize) -> String {
    (0..len).map(|i| (b'a' + (i % 26) as u8) as char).collect()
}

fn mounted(path: &Path) -> bool {
    std::fs::read_to_string("/proc/self/mountinfo")
        .unwrap_or_default()
        .contains(&format!(" {} ", path.display()))
}

struct Setup {
    server: Server,
    home: tempfile::TempDir,
    inventory: Arc<InventoryDb>,
}

async fn setup() -> Setup {
    let _ = tracing_subscriber::fmt()
        .with_env_filter(std::env::var("RUST_LOG").unwrap_or_else(|_| "vfs=debug,uploader=info".into()))
        .with_test_writer()
        .try_init();
    let home = tempfile::tempdir().unwrap();
    // SAFETY: the e2e tests run alone (`--test-threads=1`).
    unsafe { std::env::set_var("HOME", home.path()) };
    let server = Server::connect().await;
    server.folder("").await.expect("test root");
    let inventory = Arc::new(InventoryDb::with_path(home.path().join("meta.db")).unwrap());
    Setup { server, home, inventory }
}

async fn mount(setup: &Setup, client: Arc<Client>, url: &str) -> (Arc<VirtualDrive>, PathBuf) {
    let mount_point = setup.home.path().join("Fylvo");
    let drive = VirtualDrive::start("e2e-drive", &mount_point, &setup.server.root, url, client, setup.inventory.clone())
        .await
        .expect("mount");
    assert!(mounted(&mount_point));
    (drive, mount_point)
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore]
async fn a_file_open_for_writing_when_the_app_ends_is_kept_as_a_copy() {
    let setup = setup().await;
    let server = &setup.server;
    let original = pattern(2 * MIB);
    server.upload("doc.bin", &original, None).await.unwrap();
    let (drive, mnt) = mount(&setup, server.client.clone(), &server.url).await;

    // A whole chunk of a file never loaded is overwritten; the app ends with the file open.
    let m = mnt.clone();
    let handle = fs(move || {
        let mut file = std::fs::OpenOptions::new().write(true).open(m.join("doc.bin")).unwrap();
        file.write_all(&vec![b'X'; MIB]).unwrap();
        file
    })
    .await;
    drive.stop();
    drop(handle);
    drop(drive);

    // At the next start the content goes to a conflict copy: our chunk, the server's rest.
    let (drive, _mnt) = mount(&setup, server.client.clone(), &server.url).await;
    let find_copy = || async { server_names(server, "").await.into_iter().find(|n| n.contains("doc") && n != "doc.bin") };
    wait_for("recovered copy on the server", || async {
        match find_copy().await {
            Some(copy) => server_bytes(server, &copy).await.is_some_and(|b| b.len() == 2 * MIB),
            None => false,
        }
    })
    .await;
    let saved = server_bytes(server, &find_copy().await.unwrap()).await.unwrap();
    assert_eq!(saved.len(), 2 * MIB);
    assert!(saved[..MIB].iter().all(|b| *b == b'X'), "the written chunk was replaced by the server's bytes");
    assert_eq!(saved[MIB..], original.as_bytes()[MIB..]);
    assert_eq!(server_bytes(server, "doc.bin").await.unwrap(), original.as_bytes());
    drive.stop();
}

/// Not a test: mounts a drive for checks by hand (`kill -9`, file managers) until the file
/// `$FYLVO_E2E_STOP` exists. Mount point: `$FYLVO_E2E_MOUNT`.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore]
async fn manual_mount() {
    let mount_point = PathBuf::from(std::env::var("FYLVO_E2E_MOUNT").expect("FYLVO_E2E_MOUNT"));
    let stop = PathBuf::from(std::env::var("FYLVO_E2E_STOP").expect("FYLVO_E2E_STOP"));
    let server = Server::connect().await;
    let root = std::env::var("FYLVO_E2E_ROOT").unwrap_or_else(|_| "cloudreve://my".to_string());
    let data = std::env::var("FYLVO_E2E_DATA").map(PathBuf::from).unwrap_or_else(|_| std::env::temp_dir().join("fylvo-manual"));
    std::fs::create_dir_all(&data).unwrap();
    // SAFETY: runs alone.
    unsafe { std::env::set_var("HOME", &data) };
    let inventory = Arc::new(InventoryDb::with_path(data.join("meta.db")).unwrap());
    let drive = VirtualDrive::start("manual", &mount_point, &root, &server.url, events::client(&server).await, inventory)
        .await
        .expect("mount");
    println!("mounted at {}", mount_point.display());
    while !stop.exists() {
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    drive.stop();
}
