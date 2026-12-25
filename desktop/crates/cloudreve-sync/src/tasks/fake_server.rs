//! Fylvo: a small stand-in for the server in tests: files of one folder with versions, upload
//! sessions (listed as soon as they start, as the server does) and downloads.

use axum::{
    Json, Router,
    body::Bytes,
    extract::{Path as UrlPath, Query, State},
    http::StatusCode,
    response::{IntoResponse, Response, Sse, sse::Event},
    routing::{get, post, put},
};
use serde_json::{Value, json};
use std::collections::{BTreeMap, HashMap, HashSet};
use std::sync::{Arc, Mutex, MutexGuard};
use tokio::sync::mpsc::UnboundedSender;

pub(crate) const ROOT: &str = "cloudreve://my/T";
/// An access token as the client accepts it (it only looks for scopes).
pub(crate) const TOKEN: &str = "e30.eyJzY29wZXMiOlsiYSJdfQ.s";
const DATE: &str = "2026-11-19T10:00:00Z";
/// The version of a file that has none yet: not empty on the server either.
const NO_VERSION: &str = "v0";

#[derive(Clone)]
pub(crate) struct FakeFile {
    pub id: String,
    pub content: String,
    pub version: String,
    /// The upload that is not finished.
    pub session: Option<String>,
    size: usize,
    folder: bool,
}

#[derive(Default)]
pub(crate) struct Inner {
    /// The answer to a client that listens for events.
    pub resumed: bool,
    pub streams: Vec<UnboundedSender<Event>>,
    /// No keep-alive goes out: a dead line.
    pub silent: bool,
    /// By name, those in a folder by path (`sub/a.txt`).
    pub files: BTreeMap<String, FakeFile>,
    /// Deleted files, by name.
    pub trash: BTreeMap<String, FakeFile>,
    /// What was asked for: `create a.txt`, `chunk s1`, `cancel s1`, `share a.txt`.
    pub log: Vec<String>,
    /// Kinds of requests (as in the log) answered with 503.
    pub down: HashSet<&'static str>,
    /// Kinds of requests that are carried out, but answered with 503 (`chunk`, `create`, `mkdir`).
    pub lost: HashSet<&'static str>,
    /// Clients may choose the ids of their upload sessions, each once (older servers: not).
    pub named: bool,
    used: HashSet<String>,
    /// A cancel is refused: the file is locked (an older server, asked for an id it does not know).
    pub locked: bool,
    /// Kinds of requests that are never answered (`create` is carried out, `chunk` is not).
    pub stuck: HashSet<&'static str>,
    /// Kinds of requests whose answer waits until they are taken out (`list` as it was when asked).
    pub held: HashSet<&'static str>,
    /// The id of the listed top folder.
    pub top_id: Option<String>,
    /// Runs after a listing was made, before it is answered.
    pub on_list: Option<Box<dyn Fn() + Send>>,
    /// The clients that sent content, as they named themselves.
    pub uploaders: Vec<Option<String>>,
    /// Listings are refused with this code.
    pub refuse_list: Option<i32>,
    /// The answer to who asks for a download link.
    pub no_url: Option<Value>,
    /// Uploads are refused with this code.
    pub refuse: Option<i32>,
    /// A program writes to this file while it uploads.
    pub written: Option<std::path::PathBuf>,
    /// Another device replaces a file while its link is made.
    pub replaced: bool,
    /// Another device replaces this file right after it was asked for.
    pub replaced_after_info: Option<String>,
    /// An older server: ids of changes are not looked at.
    pub ignores_ids: bool,
    /// How the download that asks for bytes from here on is answered (the first is number 0).
    pub on_raw: Option<Box<dyn Fn(usize, usize) -> Raw + Send>>,
    /// Downloads answered right now.
    pub downloads: usize,
    count: usize,
}

/// The answer to a download.
#[derive(Clone, Copy)]
pub(crate) enum Raw {
    Refused,
    /// All of the file, whatever was asked for.
    Whole,
    /// Another part than the one asked for.
    Other,
    /// This many bytes (or all if there are fewer), then the end.
    Part(usize, End),
}

#[derive(Clone, Copy, PartialEq)]
pub(crate) enum End {
    Close,
    Cut,
    /// Nothing more comes and the connection stays, until `on_raw` is gone.
    Hang,
}

struct Download(FakeServer);

impl Drop for Download {
    fn drop(&mut self) {
        self.0.lock().downloads -= 1;
    }
}

#[derive(Clone)]
pub(crate) struct FakeServer {
    pub url: String,
    inner: Arc<Mutex<Inner>>,
}

fn name_of(uri: &str) -> String {
    let name = uri.trim_start_matches(ROOT).trim_start_matches('/');
    decode(name)
}

fn decode(text: &str) -> String {
    url::Url::parse(&format!("http://x/?n={}", text.replace('+', "%2B")))
        .ok()
        .and_then(|url| url.query_pairs().next().map(|(_, v)| v.to_string()))
        .unwrap_or_default()
}

fn ok(data: Value) -> Response {
    Json(json!({ "code": 0, "msg": "", "data": data })).into_response()
}

fn error(code: i32) -> Response {
    Json(json!({ "code": code, "msg": format!("refused with {code}") })).into_response()
}

fn file_json(name: &str, file: &FakeFile) -> Value {
    json!({
        "type": file.folder as i32, "id": file.id, "name": name, "created_at": DATE,
        "updated_at": DATE, "size": file.content.len(), "path": format!("{ROOT}/{name}"),
        "primary_entity": file.version,
        "metadata": file.session.as_ref().map(|s| json!({ "sys:upload_session_id": s })),
    })
}

type Shared = State<FakeServer>;
type Params = Query<HashMap<String, String>>;

impl FakeServer {
    pub(crate) async fn start() -> Self {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let server = Self {
            url: format!("http://{}", listener.local_addr().unwrap()),
            inner: Default::default(),
        };
        let app = Router::new()
            .route("/api/v4/file/events", get(events))
            .route("/api/v4/file", get(list).delete(delete))
            .route("/api/v4/file/create", post(create_folder))
            .route("/api/v4/file/rename", post(rename))
            .route("/api/v4/file/restore", post(restore))
            .route("/api/v4/file/info", get(info))
            .route("/api/v4/file/url", post(file_url))
            .route("/api/v4/file/upload", put(create).delete(cancel))
            .route("/api/v4/file/upload/:session/:index", post(chunk))
            .route("/api/v4/share", put(share))
            .route("/raw/:name", get(raw))
            .with_state(server.clone());
        tokio::spawn(async move { axum::serve(listener, app).await });
        server
    }

    pub(crate) fn lock(&self) -> MutexGuard<'_, Inner> {
        self.inner.lock().unwrap()
    }

    pub(crate) fn put(&self, name: &str, content: &str, version: &str) {
        let id = format!("id-{name}");
        let file = FakeFile { id, content: content.into(), version: version.into(), session: None, size: 0, folder: false };
        self.lock().files.insert(name.into(), file);
    }

    /// A copy made on the server is another file with the same version.
    pub(crate) fn copy(&self, name: &str, to: &str) {
        let mut inner = self.lock();
        let file = FakeFile { id: format!("copy-{to}"), ..inner.files[name].clone() };
        inner.files.insert(to.into(), file);
    }

    /// An upload of `name` that was started and is not finished.
    pub(crate) fn put_unfinished(&self, name: &str, session: &str, size: usize) {
        let file = FakeFile {
            id: format!("id-{name}"),
            content: String::new(),
            version: NO_VERSION.into(),
            session: Some(session.into()),
            size,
            folder: false,
        };
        self.lock().files.insert(name.into(), file);
    }

    pub(crate) fn content(&self, name: &str) -> Option<String> {
        self.lock().files.get(name).map(|file| file.content.clone())
    }

    /// The files whose upload is finished.
    pub(crate) fn finished(&self) -> Vec<String> {
        self.lock().files.iter().filter(|(_, f)| f.session.is_none()).map(|(n, _)| n.clone()).collect()
    }

    /// The id of the `n`th upload session (no other server has it: the tests share an inventory).
    pub(crate) fn session(&self, n: usize) -> String {
        format!("s{n}-{}", self.url.rsplit(':').next().unwrap())
    }

    async fn wait_if_stuck(&self, kind: &'static str) {
        if self.lock().stuck.contains(kind) {
            std::future::pending::<()>().await;
        }
        while self.lock().held.contains(kind) {
            tokio::time::sleep(std::time::Duration::from_millis(5)).await;
        }
    }

    pub(crate) fn put_folder(&self, name: &str) {
        self.put(name, "", "");
        let mut inner = self.lock();
        let folder = inner.files.get_mut(name).unwrap();
        (folder.folder, folder.id) = (true, format!("folder-{name}"));
    }

    /// How many requests of this kind came.
    pub(crate) fn count(&self, kind: &str) -> usize {
        self.lock().log.iter().filter(|line| line.split(' ').next() == Some(kind)).count()
    }

    /// Note a request; `Some`: it is not answered.
    fn note(&self, kind: &'static str, what: &str) -> Option<Response> {
        let mut inner = self.lock();
        inner.log.push(format!("{kind} {what}"));
        inner.down.contains(kind).then(|| StatusCode::SERVICE_UNAVAILABLE.into_response())
    }
}

async fn list(State(server): Shared, Query(params): Params) -> Response {
    let folder = name_of(&params["uri"]);
    if let Some(down) = server.note("list", &folder) {
        return down;
    }
    if let Some(code) = server.lock().refuse_list {
        return error(code);
    }
    let files: Vec<Value> = server.lock().files.iter()
        .filter_map(|(path, file)| {
            let (parent, name) = path.rsplit_once('/').unwrap_or(("", path));
            (parent == folder).then(|| file_json(name, file))
        })
        .collect();
    let top = server.lock().top_id.clone().filter(|_| folder.is_empty());
    let top = top.map(|id| {
        json!({ "type": 1, "id": id, "name": "T", "created_at": DATE, "updated_at": DATE, "size": 0, "path": ROOT })
    });
    server.wait_if_stuck("list").await;
    if let Some(run) = &server.lock().on_list {
        run();
    }
    ok(json!({
        "files": files,
        "parent": top,
        "pagination": { "page": 0, "page_size": 1000 },
        "props": { "max_page_size": 1000, "order_by_options": [], "order_direction_options": [] },
    }))
}

async fn create_folder(State(server): Shared, Json(request): Json<Value>) -> Response {
    let name = name_of(request["uri"].as_str().unwrap());
    if let Some(down) = server.note("mkdir", &name) {
        return down;
    }
    server.put_folder(&name);
    let inner = server.lock();
    match inner.lost.contains("mkdir") {
        true => StatusCode::SERVICE_UNAVAILABLE.into_response(),
        false => ok(file_json(&name, &inner.files[&name])),
    }
}

async fn events(State(server): Shared) -> Response {
    let mut inner = server.lock();
    inner.log.push("events".into());
    let (stream, received) = tokio::sync::mpsc::unbounded_channel();
    let answer = Event::default().event(if inner.resumed { "resumed" } else { "subscribed" }).data("x");
    let _ = stream.send(answer);
    let (keep_alive, shared) = (stream.downgrade(), server.clone());
    tokio::spawn(async move {
        while let Some(stream) = keep_alive.upgrade() {
            {
                // Sent under the lock: none comes after `silent` was set.
                let inner = shared.lock();
                if !inner.silent {
                    let _ = stream.send(Event::default().event("keep-alive").data("x"));
                }
            }
            drop(stream);
            tokio::time::sleep(std::time::Duration::from_millis(200)).await;
        }
    });
    inner.streams.push(stream);
    Sse::new(futures::stream::unfold(received, |mut received| async move {
        received.recv().await.map(|event| (Ok::<_, std::convert::Infallible>(event), received))
    }))
    .into_response()
}

async fn info(State(server): Shared, Query(params): Params) -> Response {
    if let Some(id) = params.get("id") {
        let inner = server.lock();
        let Some((name, file)) = inner.trash.iter().find(|(_, file)| &file.id == id) else {
            return error(40016);
        };
        let mut answer = file_json(name, file);
        answer["path"] = json!(format!("cloudreve://trash/{id}"));
        return ok(answer);
    }
    let name = name_of(&params["uri"]);
    if let Some(down) = server.note("info", &name) {
        return down;
    }
    server.wait_if_stuck("info").await;
    let mut inner = server.lock();
    let answer = match inner.files.get(&name) {
        Some(file) => ok(file_json(&name, file)),
        None => error(40016),
    };
    if inner.replaced_after_info.as_ref() == Some(&name) {
        inner.files.get_mut(&name).unwrap().id = "another".into();
    }
    answer
}

impl Inner {
    /// What is wrong with a change of the file at `uri` that names it by its id.
    fn refusal(&self, uri: &str, request: &Value) -> Option<i32> {
        let Some(file) = self.files.get(&name_of(uri)) else {
            return Some(40016);
        };
        let other = request["ids"][uri].as_str().is_some_and(|id| id != file.id);
        (other && !self.ignores_ids).then_some(40915)
    }
}

async fn delete(State(server): Shared, Json(request): Json<Value>) -> Response {
    let mut inner = server.lock();
    let mut errors = HashMap::new();
    for uri in request["uris"].as_array().unwrap() {
        let uri = uri.as_str().unwrap();
        inner.log.push(format!("delete {}", name_of(uri)));
        match inner.refusal(uri, &request) {
            Some(code) => {
                errors.insert(uri.to_string(), json!({ "code": code, "msg": "refused" }));
            }
            None => {
                let name = name_of(uri);
                if let Some(file) = inner.files.remove(&name) {
                    inner.trash.insert(name, file);
                }
            }
        }
    }
    let code = if errors.is_empty() { 0 } else { 40081 };
    Json(json!({ "code": code, "msg": "", "aggregated_error": errors })).into_response()
}

async fn rename(State(server): Shared, Json(request): Json<Value>) -> Response {
    let mut inner = server.lock();
    let uri = request["uri"].as_str().unwrap();
    inner.log.push(format!("rename {}", name_of(uri)));
    if let Some(code) = inner.refusal(uri, &request) {
        return error(code);
    }
    let name = request["new_name"].as_str().unwrap();
    let old = name_of(uri);
    let new = old.rsplit_once('/').map_or(name.to_string(), |(parent, _)| format!("{parent}/{name}"));
    let answer = ok(file_json(name, &inner.files[&old]));
    // With what is below a folder.
    let files = std::mem::take(&mut inner.files);
    inner.files = files.into_iter().map(|(path, file)| match path.strip_prefix(&old) {
        Some(rest) if rest.is_empty() || rest.starts_with('/') => (format!("{new}{rest}"), file),
        _ => (path, file),
    }).collect();
    answer
}

async fn restore(State(server): Shared, Json(request): Json<Value>) -> Response {
    let uri = request["uris"][0].as_str().unwrap();
    if let Some(down) = server.note("restore", uri) {
        return down;
    }
    let mut inner = server.lock();
    let id = request["ids"][uri].as_str().unwrap().to_string();
    let name = inner.trash.iter().find(|(_, file)| file.id == id).unwrap().0.clone();
    let file = inner.trash.remove(&name).unwrap();
    inner.files.insert(name, file);
    ok(Value::Null)
}

async fn file_url(State(server): Shared, Json(request): Json<Value>) -> Response {
    server.note("url", "");
    server.wait_if_stuck("url").await;
    if let Some(answer) = &server.lock().no_url {
        return Json(answer.clone()).into_response();
    }
    let name = name_of(request["uris"][0].as_str().unwrap());
    if server.content(&name).is_none() {
        return error(404);
    }
    ok(json!({ "urls": [{ "url": format!("{}/raw/{name}", server.url) }], "expires": DATE }))
}

async fn raw(State(server): Shared, UrlPath(name): UrlPath<String>, headers: axum::http::HeaderMap) -> Response {
    let nth = server.count("raw");
    server.note("raw", &name);
    server.wait_if_stuck("raw").await;
    let range = headers.get("range").and_then(|range| range.to_str().ok()?.strip_prefix("bytes=")?.split_once('-'));
    match (server.content(&name), range) {
        (Some(content), Some((from, to))) => {
            let (start, end): (usize, usize) = (from.parse().unwrap(), to.parse().unwrap());
            let answer = server.lock().on_raw.as_ref().map(|answer| answer(nth, start));
            let part = content[start..=end].to_string();
            match answer {
                None => {}
                Some(Raw::Refused) => return StatusCode::SERVICE_UNAVAILABLE.into_response(),
                Some(Raw::Whole) => return content.into_response(),
                Some(Raw::Other) => {
                    let header = format!("bytes 0-{}/{}", end - start, content.len());
                    return (StatusCode::PARTIAL_CONTENT, [("content-range", header)], part).into_response();
                }
                Some(Raw::Part(len, last)) => {
                    server.lock().downloads += 1;
                    let header = format!("bytes {from}-{to}/{}", content.len());
                    let body = in_pieces(Download(server.clone()), part, len, last);
                    return (StatusCode::PARTIAL_CONTENT, [("content-range", header)], body).into_response();
                }
            }
            let header = format!("bytes {from}-{to}/{}", content.len());
            (StatusCode::PARTIAL_CONTENT, [("content-range", header)], part).into_response()
        }
        (Some(content), None) => content.into_response(),
        (None, _) => StatusCode::NOT_FOUND.into_response(),
    }
}

fn in_pieces(download: Download, part: String, len: usize, last: End) -> axum::body::Body {
    let part = Bytes::from(part);
    let pieces = futures::stream::unfold((download, 0), move |(download, mut at)| {
        let part = part.clone();
        async move {
            // A little at a time, so reads come in between.
            tokio::time::sleep(std::time::Duration::from_micros(200)).await;
            if at >= len.min(part.len()) && at < part.len() {
                if last == End::Cut {
                    return Some((Err(std::io::Error::other("cut")), (download, part.len())));
                }
                while last == End::Hang && download.0.lock().on_raw.is_some() {
                    tokio::time::sleep(std::time::Duration::from_millis(5)).await;
                }
            }
            let to = if last == End::Hang && at >= len { part.len() } else { len.min(part.len()) };
            let piece = part.slice(at.min(to)..to.min(at + 50_000));
            at += piece.len();
            (!piece.is_empty()).then_some((Ok(piece), (download, at)))
        }
    });
    axum::body::Body::from_stream(pieces)
}

async fn create(server: Shared, request: Json<Value>) -> Response {
    let answer = create_now(State(server.0.clone()), request);
    server.wait_if_stuck("create").await;
    answer
}

fn create_now(State(server): Shared, Json(request): Json<Value>) -> Response {
    let name = name_of(request["uri"].as_str().unwrap());
    if let Some(down) = server.note("create", &name) {
        return down;
    }
    let mut inner = server.lock();
    if let Some(code) = inner.refuse {
        return error(code);
    }
    inner.count += 1;
    let session = match request["session_id"].as_str().filter(|_| inner.named) {
        Some(id) if !inner.used.insert(id.to_string()) => return error(409),
        Some(id) => id.to_string(),
        None => server.session(inner.count),
    };
    let lost = inner.lost.contains("create");
    let size = request["size"].as_u64().unwrap() as usize;
    match inner.files.get_mut(&name) {
        Some(file) if file.folder || request["entity_type"].is_null() => return error(40004),
        Some(file) if request["previous"].as_str().is_some_and(|v| v != file.version) => return error(40076),
        Some(file) if request["file_id"].as_str().is_some_and(|id| id != file.id) => return error(40076),
        Some(file) if file.session.is_some() => return error(40073),
        Some(file) => {
            file.session = Some(session.clone());
            file.size = size;
        }
        None => {
            let file = FakeFile {
                id: format!("id-{name}"),
                content: String::new(),
                version: NO_VERSION.into(),
                session: Some(session.clone()),
                size,
                folder: false,
            };
            inner.files.insert(name.clone(), file);
        }
    }
    if lost {
        return StatusCode::SERVICE_UNAVAILABLE.into_response();
    }
    ok(json!({
        "session_id": session, "expires": 4_000_000_000i64, "chunk_size": 0,
        "callback_secret": "", "uri": request["uri"], "entity_id": format!("v-{session}"),
        "storage_policy": { "id": "p", "name": "p", "type": "local", "max_size": 0 },
    }))
}

async fn share(State(server): Shared, Json(request): Json<Value>) -> Response {
    let name = name_of(request["uri"].as_str().unwrap());
    if let Some(down) = server.note("share", &name) {
        return down;
    }
    let mut inner = server.lock();
    if inner.replaced {
        inner.files.get_mut(&name).unwrap().id = "another".into();
    }
    ok(json!(format!("https://fylvo.test/s/{name}")))
}

async fn chunk(
    State(server): Shared,
    UrlPath((session, _)): UrlPath<(String, usize)>,
    headers: axum::http::HeaderMap,
    body: Bytes,
) -> Response {
    let uploader = headers.get("x-cr-client-id").map(|id| id.to_str().unwrap().to_string());
    server.lock().uploaders.push(uploader);
    if let Some(down) = server.note("chunk", &session) {
        return down;
    }
    server.wait_if_stuck("chunk").await;
    let mut inner = server.lock();
    let Some(file) = inner.files.values_mut().find(|file| file.session.as_deref() == Some(&session)) else {
        return error(40011);
    };
    assert_eq!(body.len(), file.size);
    file.content = String::from_utf8(body.to_vec()).unwrap();
    file.version = format!("v-{session}");
    file.session = None;
    if let Some(path) = &inner.written {
        let mut file = std::fs::OpenOptions::new().append(true).open(path).unwrap();
        std::io::Write::write_all(&mut file, b"x").unwrap();
    }
    if inner.lost.contains("chunk") {
        return StatusCode::SERVICE_UNAVAILABLE.into_response();
    }
    ok(Value::Null)
}

async fn cancel(State(server): Shared, Json(request): Json<Value>) -> Response {
    let session = request["id"].as_str().unwrap().to_string();
    if let Some(down) = server.note("cancel", &session) {
        return down;
    }
    let mut inner = server.lock();
    let name = inner.files.iter().find(|(_, f)| f.session.as_deref() == Some(&session)).map(|(n, _)| n.clone());
    match name {
        None if inner.locked => return error(40073),
        None => return error(404),
        Some(name) if inner.files[&name].version == NO_VERSION => {
            inner.files.remove(&name);
        }
        Some(name) => inner.files.get_mut(&name).unwrap().session = None,
    }
    ok(Value::Null)
}
