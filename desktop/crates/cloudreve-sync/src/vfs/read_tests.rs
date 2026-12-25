//! Fylvo: reading files while they are loaded, against `fake_server.rs`.

use super::super::chunks::{CHUNK, READ_AHEAD};
use super::tests::drive;
use super::*;
use crate::tasks::fake_server::{End, FakeServer, Raw};

const PIECE: u64 = 128 * 1024;

/// The next number of a row that is the same in each run.
fn random(seed: &mut u64) -> u64 {
    *seed ^= *seed << 13;
    *seed ^= *seed >> 7;
    *seed ^= *seed << 17;
    *seed
}

struct Setup {
    server: FakeServer,
    drive: Arc<Drive>,
    ino: u64,
    text: Arc<String>,
    _dir: tempfile::TempDir,
}

async fn setup(chunks: u64) -> Setup {
    let dir = tempfile::tempdir().unwrap();
    let server = FakeServer::start().await;
    let mut seed = 42;
    let text: String = (0..chunks * CHUNK / 8 + 1000).map(|_| format!("{:08x}", random(&mut seed) as u32)).collect();
    server.put("a.bin", &text, "v1");
    let drive = drive(&server.url, dir.path()).await;
    drive.refresh_now(ROOT).await.unwrap();
    let ino = Drive::find(&drive.tree(), "a.bin").unwrap();
    Setup { server, drive, ino, text: Arc::new(text), _dir: dir }
}

/// A program that has the file open.
#[derive(Clone)]
struct Program {
    drive: Arc<Drive>,
    ino: u64,
    fh: u64,
    text: Arc<String>,
}

impl Setup {
    fn open(&self) -> Program {
        let (fh, _) = self.drive.open(self.ino, false, false, false).unwrap();
        Program { drive: self.drive.clone(), ino: self.ino, fh, text: self.text.clone() }
    }

    /// Answer downloads from byte `from` on like this, others as they are.
    fn answer(&self, from: u64, raw: Raw) {
        self.server.lock().on_raw =
            Some(Box::new(move |_, start| if start as u64 >= from { raw } else { Raw::Part(usize::MAX, End::Close) }));
    }
}

impl Program {
    /// Read as `fs.rs` does it. What comes is right, or an error.
    async fn read(&self, offset: u64) -> Result<(), Errno> {
        let (_, cell, _) = self.drive.handle_cell(self.fh).unwrap();
        let sequential = self.drive.note_read(self.fh, offset, PIECE as u32);
        let work = async {
            if self.drive.read_needs(&cell, offset, PIECE as u32) {
                return self.drive.read(self.ino, cell, offset, PIECE as u32, sequential).await;
            }
            if sequential {
                self.drive.read_ahead(self.ino, &cell, offset + PIECE);
            }
            Ok(cell.read_at(offset, PIECE as u32).unwrap())
        };
        let data = tokio::time::timeout(Duration::from_secs(20), work).await.expect("a read waits for ever")?;
        let end = (offset + PIECE).min(self.text.len() as u64);
        assert!(data == self.text.as_bytes()[offset as usize..end as usize], "wrong bytes at {offset}");
        Ok(())
    }

    async fn read_through(&self, from: u64, to: u64) {
        for offset in (from..to).step_by(PIECE as usize) {
            self.read(offset).await.unwrap();
        }
    }
}

async fn requests(server: &FakeServer, count: usize) {
    let waiting = async {
        while server.count("raw") < count {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    };
    tokio::time::timeout(Duration::from_secs(20), waiting).await.expect("not this many requests");
}

async fn downloads(server: &FakeServer, count: usize) {
    let waiting = async {
        while server.lock().downloads != count {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
    };
    tokio::time::timeout(Duration::from_secs(20), waiting).await.expect("not this many downloads");
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn reads_and_jumps_from_many_programs_get_the_right_bytes() {
    for round in 0..4u64 {
        let setup = setup(24).await;
        setup.server.lock().on_raw = Some(Box::new(move |nth, start| match (nth as u64 * 5 + round) % 11 {
            0 => Raw::Refused,
            1 => Raw::Whole,
            2 if start > 0 => Raw::Other,
            3 => Raw::Part(1_500_000, End::Cut),
            4 => Raw::Part(700_000, End::Close),
            5 => Raw::Part(2_100_000, End::Cut),
            _ => Raw::Part(usize::MAX, End::Close),
        }));
        let size = setup.text.len() as u64;
        // Two threads each share an open file, as players do.
        let programs: Vec<Program> = (0..4).map(|_| setup.open()).collect();
        let threads: Vec<_> = (0..8u64)
            .map(|thread| {
                let program = programs[thread as usize / 2].clone();
                tokio::spawn(async move {
                    let mut seed = round * 100 + thread + 1;
                    let mut right = 0;
                    for _ in 0..12 {
                        let mut offset = random(&mut seed) % size;
                        for _ in 0..random(&mut seed) % 30 {
                            right += program.read(offset).await.is_ok() as u32;
                            offset += PIECE;
                            if offset >= size {
                                break;
                            }
                        }
                    }
                    right
                })
            })
            .collect();
        for thread in threads {
            assert!(thread.await.unwrap() > 0);
        }
        // What the errors left out comes when it is asked for again.
        setup.server.lock().on_raw = None;
        programs[0].read_through(0, size).await;
        for program in programs {
            setup.drive.release(program.fh);
        }
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn a_read_goes_on_as_soon_as_its_own_bytes_are_here() {
    let setup = setup(12).await;
    let program = setup.open();
    program.read(0).await.unwrap();
    // The request for what follows stops in its third chunk.
    setup.answer(CHUNK, Raw::Part(2 * CHUNK as usize + 1000, End::Hang));
    program.read_through(PIECE, 3 * CHUNK).await;
    let waiting = tokio::spawn({
        let program = program.clone();
        async move { program.read(3 * CHUNK).await }
    });
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert!(!waiting.is_finished());
    setup.server.lock().on_raw = None;
    waiting.await.unwrap().unwrap();
    assert_eq!(setup.server.count("raw"), 2);
}

#[tokio::test(flavor = "multi_thread")]
async fn a_jump_stops_a_read_ahead_unless_somebody_waits_for_it() {
    let setup = setup(24).await;
    let program = setup.open();
    program.read(0).await.unwrap();
    setup.answer(CHUNK, Raw::Part(CHUNK as usize + 1000, End::Hang));
    program.read_through(PIECE, 2 * CHUNK).await;
    downloads(&setup.server, 1).await;

    // Another program waits for the part that hangs: the jump waits too.
    let other = setup.open();
    let (waiting, jump) = (other.clone(), program.clone());
    let waiting = tokio::spawn(async move { waiting.read(2 * CHUNK).await });
    tokio::time::sleep(Duration::from_millis(100)).await;
    let jump = tokio::spawn(async move { jump.read(20 * CHUNK).await });
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert!(!waiting.is_finished() && !jump.is_finished());
    assert_eq!(setup.server.lock().downloads, 1);
    setup.server.lock().on_raw = None;
    waiting.await.unwrap().unwrap();
    jump.await.unwrap().unwrap();

    // Nobody waits: it does not.
    let program = setup.open();
    setup.answer(12 * CHUNK, Raw::Part(1000, End::Hang));
    program.read(10 * CHUNK).await.unwrap();
    setup.drive.read_ahead(setup.ino, &program.drive.handle_cell(program.fh).unwrap().1, 12 * CHUNK);
    downloads(&setup.server, 1).await;
    setup.answer(21 * CHUNK, Raw::Part(usize::MAX, End::Close));
    program.read(22 * CHUNK).await.unwrap();
    downloads(&setup.server, 0).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn closing_the_file_ends_its_download() {
    let setup = setup(12).await;
    let (program, other) = (setup.open(), setup.open());
    program.read(0).await.unwrap();
    setup.answer(CHUNK, Raw::Part(1000, End::Hang));
    program.read(PIECE).await.unwrap();
    downloads(&setup.server, 1).await;
    setup.drive.release(program.fh);
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(setup.server.lock().downloads, 1, "the other program has it open");
    setup.drive.release(other.fh);
    downloads(&setup.server, 0).await;
}

/// A read-ahead loads whole chunks: also a read behind its last byte waits for it.
#[tokio::test(flavor = "multi_thread")]
async fn a_read_in_the_last_chunk_of_a_read_ahead_keeps_it() {
    let setup = setup(24).await;
    let (program, jump) = (setup.open(), setup.open());
    let (_, cell, _) = setup.drive.handle_cell(program.fh).unwrap();
    setup.answer(0, Raw::Part(1000, End::Hang));
    setup.drive.read_ahead(setup.ino, &cell, PIECE);
    downloads(&setup.server, 1).await;
    let waiting = tokio::spawn(async move { program.read(READ_AHEAD + 4 * PIECE).await });
    tokio::time::sleep(Duration::from_millis(100)).await;
    let jump = tokio::spawn(async move { jump.read(20 * CHUNK).await });
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert_eq!(setup.server.count("raw"), 1);
    setup.server.lock().on_raw = None;
    waiting.await.unwrap().unwrap();
    jump.await.unwrap().unwrap();
    assert_eq!(setup.server.count("raw"), 2);
}

/// Another program changed the file and deleted it, or put another one in its place.
#[tokio::test(flavor = "multi_thread")]
async fn a_file_that_is_gone_gives_an_error_and_no_zeros() {
    let setup = setup(12).await;
    let program = setup.open();
    program.read(0).await.unwrap();
    let (_, cell, _) = setup.drive.handle_cell(program.fh).unwrap();
    setup.drive.contents.remove(&cell);
    assert_eq!(program.read(5 * CHUNK).await, Err(Errno::EIO));
    assert_eq!(setup.server.count("raw"), 1, "nothing is asked for");
    // What was loaded is still there.
    program.read(PIECE).await.unwrap();
}

/// The file goes while a read loads it: an error, but not for what a program wrote meanwhile.
#[tokio::test(flavor = "multi_thread")]
async fn a_file_that_goes_while_it_is_loaded_keeps_what_was_written() {
    for written in [true, false] {
        let setup = setup(12).await;
        let program = setup.open();
        let (_, cell, _) = setup.drive.handle_cell(program.fh).unwrap();
        setup.server.lock().held.insert("raw");
        let reading = tokio::spawn(async move { program.read(5 * CHUNK).await });
        requests(&setup.server, 1).await;
        if written {
            let chunk = setup.text.as_bytes()[5 * CHUNK as usize..6 * CHUNK as usize].to_vec();
            setup.drive.write(setup.ino, cell.clone(), 5 * CHUNK, chunk, || false).await.unwrap();
        }
        setup.drive.contents.remove(&cell);
        setup.server.lock().held.clear();
        assert_eq!(reading.await.unwrap(), if written { Ok(()) } else { Err(Errno::EIO) });
        assert_eq!(setup.server.count("raw"), 1, "not asked for again");
    }
}

/// Two requests and then an error, whether a read loads alone or far ahead.
#[tokio::test(flavor = "multi_thread")]
async fn a_read_tries_twice() {
    let setup = setup(12).await;
    let program = setup.open();
    let (_, cell, _) = setup.drive.handle_cell(program.fh).unwrap();
    program.read(0).await.unwrap();
    setup.answer(0, Raw::Refused);
    for sequential in [true, false] {
        let before = setup.server.count("raw");
        assert!(setup.drive.read(setup.ino, cell.clone(), CHUNK, PIECE as u32, sequential).await.is_err());
        assert_eq!(setup.server.count("raw"), before + 2, "{sequential}");
        cell.loads_to(CHUNK);
    }
    // The first may be an expired link.
    let first = setup.server.count("raw");
    setup.server.lock().on_raw =
        Some(Box::new(move |nth, _| if nth == first { Raw::Refused } else { Raw::Part(usize::MAX, End::Close) }));
    let data = setup.drive.read(setup.ino, cell, CHUNK, PIECE as u32, true).await.unwrap();
    assert!(data == setup.text.as_bytes()[CHUNK as usize..(CHUNK + PIECE) as usize]);
}

/// A program that reads on waits for the read-ahead of another one, it does not stop it.
#[tokio::test(flavor = "multi_thread")]
async fn a_program_that_reads_on_stops_no_read_ahead() {
    let setup = setup(24).await;
    let (one, two) = (setup.open(), setup.open());
    two.read(20 * CHUNK).await.unwrap();
    one.read(0).await.unwrap();
    setup.answer(CHUNK, Raw::Part(1000, End::Hang));
    one.read(PIECE).await.unwrap();
    downloads(&setup.server, 1).await;
    two.read_through(20 * CHUNK + PIECE, 21 * CHUNK).await;
    let reading = tokio::spawn(async move { two.read(21 * CHUNK).await });
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert!(!reading.is_finished());
    assert_eq!(setup.server.lock().downloads, 1);
    setup.server.lock().on_raw = None;
    reading.await.unwrap().unwrap();
}

/// Only a request for its own chunk counts as a try of a read.
#[tokio::test(flavor = "multi_thread")]
async fn a_failed_request_for_other_chunks_is_no_try() {
    let setup = setup(12).await;
    let program = setup.open();
    let (_, cell, _) = setup.drive.handle_cell(program.fh).unwrap();
    program.read(3 * CHUNK).await.unwrap();
    // The read-ahead asks for chunks 0 to 2 first, then it would for those after 3.
    setup.answer(0, Raw::Refused);
    setup.server.lock().held.insert("raw");
    setup.drive.read_ahead(setup.ino, &cell, 0);
    requests(&setup.server, 2).await;
    let waiting = tokio::spawn(async move { program.read(5 * CHUNK).await });
    tokio::time::sleep(Duration::from_millis(200)).await;
    setup.server.lock().held.clear();
    assert!(waiting.await.unwrap().is_err());
    assert_eq!(setup.server.count("raw"), 2 + 2);
}

/// "Free up space" while a file is closed: its record does not come back.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn an_evicted_file_leaves_no_record() {
    for _ in 0..5 {
        let setup = setup(6).await;
        let program = setup.open();
        program.read(0).await.unwrap();
        // Chunks that are loaded and not recorded yet.
        setup.answer(CHUNK, Raw::Part(4 * CHUNK as usize + 1000, End::Hang));
        program.read_through(PIECE, 4 * CHUNK).await;
        let key = setup.drive.handle_cell(program.fh).unwrap().1.key();
        let closing = std::thread::spawn(move || program.drive.release(program.fh));
        let begun = Instant::now();
        while setup.drive.contents.evict(&key).is_none() {
            assert!(begun.elapsed() < Duration::from_secs(20));
        }
        setup.drive.store.delete_content(&key).unwrap();
        closing.join().unwrap();
        assert!(setup.drive.store.load_contents().unwrap().is_empty());
    }
}

/// It is answered on a FUSE thread.
#[tokio::test(flavor = "multi_thread")]
async fn a_refused_open_does_not_wait_for_the_store() {
    let setup = setup(6).await;
    let program = setup.open();
    program.read(0).await.unwrap();
    setup.drive.release(program.fh);
    let _busy = setup.drive.persist_lock.lock().unwrap();
    let (answer, answered) = std::sync::mpsc::channel();
    let (drive, ino) = (setup.drive.clone(), setup.ino);
    std::thread::spawn(move || answer.send(drive.open(ino, false, false, true).map(|_| ())));
    assert_eq!(answered.recv_timeout(Duration::from_secs(5)).unwrap(), Err(Errno::EACCES));
    let cell = setup.drive.contents.all().pop().unwrap();
    assert_eq!(cell.lock().open, 0);
}

/// Two programs that read different parts of a file through load each part once.
#[tokio::test(flavor = "multi_thread")]
async fn two_programs_load_nothing_twice() {
    let setup = setup(48).await;
    setup.answer(0, Raw::Part(usize::MAX, End::Close));
    let (one, two) = (setup.open(), setup.open());
    let half = 24 * CHUNK;
    tokio::join!(one.read_through(0, half), two.read_through(half, 2 * half));
    // They take turns with a chunk each at worst; the jump at the start may stop one request.
    let requests = setup.server.count("raw");
    assert!(requests <= 48 + 2, "{requests} requests");
}
