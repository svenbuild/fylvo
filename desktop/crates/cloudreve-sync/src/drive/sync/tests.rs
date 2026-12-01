//! Fylvo: tests of the sync decisions (no Windows sync root needed).
use super::*;
use crate::drive::local::SyncState;

const UPDATED: &str = "2026-11-19T10:00:00Z";

fn local(is_directory: bool, state: Option<SyncState>) -> LocalFileInfo {
    LocalFileInfo {
        exists: true,
        is_directory,
        file_size: Some(10),
        last_modified: None,
        sync_state: state,
        pin_state: PinState::Unspecified,
    }
}

fn state(in_sync: bool, partial_on_disk: bool) -> Option<SyncState> {
    Some(SyncState {
        is_placeholder: true,
        in_sync,
        partial_on_disk,
    })
}

/// A normal file or folder, not a placeholder (created on this PC, not uploaded yet).
fn normal(is_directory: bool) -> LocalFileInfo {
    local(is_directory, None)
}
/// A synced placeholder whose content is on this PC.
fn hydrated_in_sync(is_directory: bool) -> LocalFileInfo {
    local(is_directory, state(true, false))
}
/// A synced placeholder that is online only (file) or never opened (folder).
fn online_only(is_directory: bool) -> LocalFileInfo {
    local(is_directory, state(true, true))
}
/// A placeholder changed on this PC.
fn modified() -> LocalFileInfo {
    local(false, state(false, false))
}

fn remote(is_folder: bool, etag: &str) -> FileResponse {
    FileResponse {
        file_type: if is_folder { file_type::FOLDER } else { file_type::FILE },
        created_at: UPDATED.to_string(),
        updated_at: UPDATED.to_string(),
        primary_entity: Some(etag.to_string()),
        ..Default::default()
    }
}

fn inventory(etag: &str) -> FileMetadata {
    FileMetadata {
        id: 1,
        drive_id: Uuid::nil(),
        is_folder: false,
        local_path: String::new(),
        created_at: 0,
        updated_at: UPDATED.parse::<DateTime<Utc>>().unwrap().timestamp(),
        etag: etag.to_string(),
        metadata: HashMap::new(),
        props: None,
        permissions: String::new(),
        shared: false,
        size: 10,
        conflict_state: None,
    }
}

fn plan_one(
    remote: Option<&FileResponse>,
    local: &LocalFileInfo,
    inventory: Option<&FileMetadata>,
    read_only: bool,
) -> SyncPlan {
    plan_after(UploadState::default(), remote, local, inventory, read_only)
}

fn plan_after(
    upload: UploadState,
    remote: Option<&FileResponse>,
    local: &LocalFileInfo,
    inventory: Option<&FileMetadata>,
    read_only: bool,
) -> SyncPlan {
    let mut plan = SyncPlan::default();
    let path = PathBuf::from(r"C:\S\x");
    plan_entry_actions(
        &path,
        SyncMode::PathOnly,
        remote,
        local,
        inventory,
        read_only,
        upload,
        &mut plan,
    );
    plan
}

fn kinds(plan: &SyncPlan) -> Vec<&'static str> {
    plan.actions
        .iter()
        .map(|action| match action {
            SyncAction::CreatePlaceholderAndInventory { .. } => "create",
            SyncAction::UpdateInventoryFromRemote { .. } => "update",
            SyncAction::QueueUpload { .. } => "upload",
            SyncAction::QueueDownload { .. } => "download",
            SyncAction::DeleteLocalAndInventory { .. } => "delete",
            SyncAction::CreateRemoteFolderIfExist { .. } => "create_remote_folder",
            SyncAction::RenameLocalWithConflict { .. } => "conflict_copy",
        })
        .collect()
}

#[test]
fn deleted_on_server_synced_file_is_deleted_here() {
    let plan = plan_one(None, &hydrated_in_sync(false), None, false);
    assert_eq!(kinds(&plan), ["delete"]);
}

#[test]
fn local_only_new_or_changed_file_is_uploaded_never_deleted() {
    assert_eq!(kinds(&plan_one(None, &normal(false), None, false)), ["upload"]);
    assert_eq!(kinds(&plan_one(None, &modified(), None, false)), ["upload"]);
}

#[test]
fn a_row_follows_an_entry_that_took_its_place_and_looks_the_same() {
    let other = |is_folder| FileResponse { id: "other".into(), ..remote(is_folder, "e1") };
    let known = |id: Option<&str>| {
        let mut row = inventory("e1");
        row.metadata.extend(id.map(|id| (FILE_ID_KEY.to_string(), id.to_string())));
        row
    };
    let plan = |is_folder, id| {
        kinds(&plan_one(Some(&other(is_folder)), &hydrated_in_sync(is_folder), Some(&known(id)), false))
    };
    assert_eq!(plan(false, Some("mine")), ["update"]);
    assert_eq!(plan(true, Some("mine")), ["update"]);
    assert!(plan(false, Some("other")).is_empty());
    assert!(plan(true, Some("other")).is_empty());
    // A file's row of an old version stays as it is, a folder's gets the ID.
    assert!(plan(false, None).is_empty());
    assert_eq!(plan(true, None), ["update"]);
    // A change made here is not covered up.
    let changed = plan_one(Some(&other(false)), &modified(), Some(&known(Some("mine"))), false);
    assert_eq!(kinds(&changed), ["upload"]);
}

#[test]
fn new_local_folder_is_uploaded_not_deleted() {
    // Before this fix the folder and all its files were deleted for good.
    let plan = plan_one(None, &normal(true), None, false);
    assert_eq!(kinds(&plan), ["create_remote_folder"]);
    assert_eq!(plan.walk_requests.len(), 1);
}

#[test]
fn deleted_on_server_folder() {
    // Never opened: no local data, removed as a whole.
    assert_eq!(kinds(&plan_one(None, &online_only(true), None, false)), ["delete"]);
    // Opened: the content is checked one by one first, the folder goes only when empty.
    let plan = plan_one(None, &hydrated_in_sync(true), None, false);
    assert_eq!(kinds(&plan), ["delete", "create_remote_folder"]);
    assert!(matches!(
        plan.actions[0],
        SyncAction::DeleteLocalAndInventory { skip_if_not_empty: true, .. }
    ));
}

#[test]
fn missing_here_but_on_server_comes_back() {
    // A lost local file is never deleted on the server by a sync pass.
    let missing = LocalFileInfo::missing();
    let plan = plan_one(Some(&remote(false, "e1")), &missing, None, false);
    assert_eq!(kinds(&plan), ["create"]);
}

#[test]
fn local_change_is_uploaded_unless_read_only() {
    let server = remote(false, "e2");
    let known = inventory("e1");
    // The server decides whether its version is the one the file was changed from.
    assert_eq!(
        kinds(&plan_one(Some(&server), &modified(), Some(&known), false)),
        ["upload"]
    );
    assert_eq!(kinds(&plan_one(Some(&server), &normal(false), None, false)), ["upload"]);
    // Read-only drive: keep the local change as a copy, take the server's version.
    assert_eq!(
        kinds(&plan_one(Some(&server), &modified(), Some(&known), true)),
        ["conflict_copy", "create"]
    );
}

#[test]
fn a_change_the_server_refused_is_kept_as_a_copy() {
    let refused = UploadState { refused: true, started: false };
    let (server, mut known) = (remote(false, "e2"), inventory("e1"));
    for local in [modified(), normal(false)] {
        let plan = plan_after(refused, Some(&server), &local, Some(&known), false);
        assert_eq!(kinds(&plan), ["conflict_copy", "create"]);
    }
    // New on both sides.
    let plan = plan_after(refused, Some(&server), &normal(false), None, false);
    assert_eq!(kinds(&plan), ["conflict_copy", "create"]);
    // Not what has no bytes here, what is in sync, and what the server has the old version of.
    let online_only_changed = local(false, state(false, true));
    assert!(plan_after(refused, Some(&server), &online_only_changed, Some(&known), false).actions.is_empty());
    let plan = plan_after(refused, Some(&server), &hydrated_in_sync(false), Some(&known), false);
    assert_eq!(kinds(&plan), ["update"]);
    let plan = plan_after(refused, Some(&remote(false, "e1")), &modified(), Some(&known), false);
    assert_eq!(kinds(&plan), ["upload"]);
    let plan = plan_after(refused, None, &modified(), Some(&known), false);
    assert_eq!(kinds(&plan), ["upload"]);
    // A conflict an older version left waiting for the user is tried again first.
    known.conflict_state = Some(crate::inventory::ConflictState::Pending);
    assert_eq!(kinds(&plan_one(Some(&server), &modified(), Some(&known), false)), ["upload"]);
}

#[test]
fn a_file_on_the_server_that_is_not_finished_is_waited_for() {
    let mut server = remote(false, "e0");
    server.metadata = Some(HashMap::from([(metadata::UPLOAD_SESSION_ID.to_string(), "s".to_string())]));
    let known = inventory("e1");
    let refused = UploadState { refused: true, started: false };
    for local in [LocalFileInfo::missing(), normal(false), modified(), hydrated_in_sync(false), normal(true)] {
        for known in [None, Some(&known)] {
            for read_only in [false, true] {
                let plan = plan_after(refused, Some(&server), &local, known, read_only);
                assert!(plan.actions.is_empty() && plan.walk_requests.is_empty(), "{local:?}: {plan:?}");
            }
        }
    }
    // Started by this PC: uploaded again (which removes what is left of it there).
    let own = UploadState { refused: false, started: true };
    assert_eq!(kinds(&plan_after(own, Some(&server), &normal(false), None, false)), ["upload"]);
    assert!(plan_after(own, Some(&server), &LocalFileInfo::missing(), None, false).actions.is_empty());
    // A finished empty file is a file like any other.
    server.metadata = None;
    assert_eq!(kinds(&plan_one(Some(&server), &LocalFileInfo::missing(), None, false)), ["create"]);
}

#[test]
fn local_change_whose_upload_failed_is_uploaded_again() {
    // The server still has the version the file was changed from: the upload was refused
    // (40905 during a case rename on the server) or failed otherwise.
    let server = remote(false, "e1");
    let known = inventory("e1");
    assert_eq!(
        kinds(&plan_one(Some(&server), &modified(), Some(&known), false)),
        ["upload"]
    );
    assert_eq!(
        kinds(&plan_one(Some(&server), &normal(false), Some(&known), false)),
        ["upload"]
    );
    // Not an online-only file (no local bytes: only its metadata changed).
    let online_only_changed = local(false, state(false, true));
    assert!(plan_one(Some(&server), &online_only_changed, Some(&known), false)
        .actions
        .is_empty());
    // Not in a read-only drive.
    assert!(plan_one(Some(&server), &modified(), Some(&known), true).actions.is_empty());
}

#[test]
fn a_file_that_appeared_after_planning_is_not_taken_for_the_servers() {
    // Excel put its new file in place after the sync saw the path empty.
    assert!(appeared_meanwhile(&normal(false)));
    assert!(appeared_meanwhile(&modified()));
    assert!(appeared_meanwhile(&normal(true)));
    // Still empty, or a placeholder the sync itself put there: created as planned.
    assert!(!appeared_meanwhile(&LocalFileInfo::missing()));
    assert!(!appeared_meanwhile(&hydrated_in_sync(false)));
    assert!(!appeared_meanwhile(&online_only(false)));
}

#[test]
fn server_change_updates_synced_file() {
    let plan = plan_one(
        Some(&remote(false, "e2")),
        &hydrated_in_sync(false),
        Some(&inventory("e1")),
        false,
    );
    assert_eq!(kinds(&plan), ["update"]);
}

#[test]
fn unchanged_file_needs_nothing() {
    let plan = plan_one(
        Some(&remote(false, "e1")),
        &hydrated_in_sync(false),
        Some(&inventory("e1")),
        false,
    );
    assert!(plan.actions.is_empty());
}

#[test]
fn doomed_paths_skip_replacements_and_without_paths_removes_all_steps() {
    let a = PathBuf::from(r"C:\S\a");
    let b = PathBuf::from(r"C:\S\b");
    let mut plan = SyncPlan::default();
    // a: deleted on the server (folder, with a walk and a re-create step).
    plan.actions.push(SyncAction::DeleteLocalAndInventory {
        path: a.clone(),
        skip_if_not_empty: true,
    });
    plan.actions
        .push(SyncAction::CreateRemoteFolderIfExist { path: a.clone() });
    insert_walk_request(
        a.clone(),
        SyncMode::PathOnly,
        WalkReason::DiffTriggered,
        WalkTiming::Immediate,
        &mut plan,
    );
    // b: replaced (file became folder on the server), no deletion.
    plan.actions.push(SyncAction::DeleteLocalAndInventory {
        path: b.clone(),
        skip_if_not_empty: false,
    });
    plan.actions.push(SyncAction::CreatePlaceholderAndInventory {
        path: b.clone(),
        remote: remote(true, ""),
    });

    let doomed = doomed_local_paths(&plan);
    assert_eq!(doomed, vec![a.clone()]);

    let held = without_paths(plan, &doomed);
    assert!(held.actions.iter().all(|action| action.path() == &b));
    assert!(held.walk_requests.is_empty());
}
