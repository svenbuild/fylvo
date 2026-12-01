//! Fylvo: files that are cut without having been loaded, against `fake_server.rs`.

use super::tests::drive;
use super::*;
use crate::tasks::fake_server::FakeServer;

#[tokio::test(flavor = "multi_thread")]
async fn a_file_cut_before_it_was_loaded_is_uploaded() {
    let _working = crate::activity::WORKING_TESTS.read().await;
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let text: String = (0..3 * 1024 * 1024).map(|i| (b'a' + (i % 26) as u8) as char).collect();
    // In the middle of a chunk, and between two.
    for (name, cut) in [("a.txt", 1_500_000), ("b.txt", 2 * 1024 * 1024)] {
        server.put(name, &text, "v1");
        std::fs::create_dir(dir.path().join(name)).unwrap();
        let drive = drive(&server.url, &dir.path().join(name)).await;
        drive.ensure_listing(ROOT, false).await.unwrap();
        let ino = Drive::find(&drive.tree(), name).unwrap();
        drive.setattr(ino, Some(cut as u64), None, None).await.unwrap();
        upload(&drive, ino).await;
        assert_eq!(drive.tree().nodes[&ino].change.as_ref().and_then(|c| c.failed.clone()), None);
        assert!(server.content(name).unwrap() == text[..cut]);
        assert!(drive.tree().nodes[&ino].change.is_none());
    }
    assert_eq!(server.finished(), ["a.txt", "b.txt"]);
}
