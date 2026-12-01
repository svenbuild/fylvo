use super::*;

#[allow(dead_code)]
#[derive(Debug, Clone)]
pub(super) enum SyncAction {
    CreatePlaceholderAndInventory {
        path: PathBuf,
        remote: FileResponse,
    },
    // Update inventory and placehodler metadata, conver to placehodler if it's not one
    UpdateInventoryFromRemote {
        path: PathBuf,
        remote: FileResponse,
        invalidate_all: bool,
    },
    QueueUpload {
        path: PathBuf,
        reason: UploadReason,
    },
    QueueDownload {
        path: PathBuf,
        remote: FileResponse,
    },
    DeleteLocalAndInventory {
        path: PathBuf,
        skip_if_not_empty: bool,
    },
    CreateRemoteFolderIfExist {
        path: PathBuf,
    },
    RenameLocalWithConflict {
        original: PathBuf,
        renamed: PathBuf,
        /// Fylvo: only while it holds a local change (else it was uploaded since it was planned).
        changed_only: bool,
    },
}

#[derive(Debug, Clone, Copy)]
pub(super) enum UploadReason {
    RemoteMismatch,
    RemoteMissing,
    /// Fylvo: an upload of this PC that was never finished.
    Unfinished,
    /// Fylvo: changed here from the version the server still has (an earlier upload failed).
    NotUploaded,
}

#[derive(Debug, Clone, Copy)]
pub(super) enum WalkReason {
    ModePropagation,
    DiffTriggered,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum WalkTiming {
    Immediate,
    Deferred,
}

#[derive(Debug, Clone)]
pub(super) struct WalkRequest {
    pub(super) path: PathBuf,
    pub(super) mode: SyncMode,
    pub(super) reason: WalkReason,
    pub(super) timing: WalkTiming,
}

#[derive(Default)]
pub(super) struct SyncPlan {
    pub(super) actions: Vec<SyncAction>,
    pub(super) walk_requests: Vec<WalkRequest>,
}

// Debug print for SyncPlan
impl fmt::Debug for SyncPlan {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        writeln!(
            f,
            "SyncPlan ({} actions, {} walks):",
            self.actions.len(),
            self.walk_requests.len()
        )?;

        for (i, action) in self.actions.iter().enumerate() {
            writeln!(f, "  [{}] {:?}", i, action)?;
        }

        for (i, walk) in self.walk_requests.iter().enumerate() {
            writeln!(f, "  [W{}] {:?}", i, walk)?;
        }

        Ok(())
    }
}

/// Fylvo: the decisions of a sync pass, kept free of I/O so they can be tested.
/// Fylvo: on Linux every file is local and a download replaces the whole file, so a server
/// change of the date alone (same content, same etag) only updates the row. Windows keeps its
/// behavior (a pinned file is downloaded again).
const ONLY_DATE_CHANGED_IS_ROW_UPDATE: bool = cfg!(target_os = "linux");

/// Fylvo: what this PC knows of its own uploads of a path.
#[derive(Debug, Clone, Copy, Default)]
pub(super) struct UploadState {
    /// The server refused the last upload: both sides changed.
    pub(super) refused: bool,
    /// An upload was started and not finished.
    pub(super) started: bool,
}

#[allow(clippy::too_many_arguments)]
pub(super) fn plan_entry_actions(
    path: &PathBuf,
    mode: SyncMode,
    remote: Option<&FileResponse>,
    local: &LocalFileInfo,
    inventory: Option<&FileMetadata>,
    read_only: bool,
    upload: UploadState,
    plan: &mut SyncPlan,
) {
    // Fylvo: the server lists a new file as soon as its upload starts. Until that is finished
    // there is nothing to compare with: no copy, download or upload. The server tells when it
    // is, or removes it. Only what this PC started and did not finish is uploaded again.
    if remote.is_some_and(upload_unfinished) {
        if upload.started && local.exists && !local.is_directory {
            plan.actions.push(SyncAction::QueueUpload {
                path: path.clone(),
                reason: UploadReason::Unfinished,
            });
        }
        return;
    }
    match (remote, local.exists) {
        (Some(remote_entry), true) => plan_entry_with_remote_and_local(
            path,
            mode,
            remote_entry,
            local,
            inventory,
            read_only,
            upload,
            plan,
        ),
        (Some(remote_entry), false) => {
            plan.actions
                .push(SyncAction::CreatePlaceholderAndInventory {
                    path: path.clone(),
                    remote: remote_entry.clone(),
                });
        }
        (None, true) => plan_entry_with_local_only(path, mode, local, plan),
        (None, false) => {}
    }
}

#[allow(clippy::too_many_arguments)]
fn plan_entry_with_remote_and_local(
    path: &PathBuf,
    mode: SyncMode,
    remote: &FileResponse,
    local: &LocalFileInfo,
    inventory: Option<&FileMetadata>,
    read_only: bool,
    upload: UploadState,
    plan: &mut SyncPlan,
) {
    let remote_is_dir = remote.file_type == file_type::FOLDER;

    if local.is_directory != remote_is_dir {
        // Fylvo: only an unchanged online-only placeholder may simply go; anything else is
        // kept as a conflict copy.
        if local.is_placeholder() && local.partial_on_disk() && local.in_sync() {
            plan.actions.push(SyncAction::DeleteLocalAndInventory {
                path: path.clone(),
                skip_if_not_empty: false,
            });
        } else {
            plan.actions.push(SyncAction::RenameLocalWithConflict {
                original: path.clone(),
                renamed: generate_conflict_path(path),
                changed_only: false,
            });
        }

        plan.actions
            .push(SyncAction::CreatePlaceholderAndInventory {
                path: path.clone(),
                remote: remote.clone(),
            });
        return;
    }

    let remote_etag = remote.primary_entity.as_deref().unwrap_or("");
    let etag_match = inventory
        .map(|entry| entry.etag == remote_etag)
        .unwrap_or(false);
    let modify_date_match = inventory
        .and_then(|entry| {
            remote
                .updated_at
                .parse::<DateTime<Utc>>()
                .ok()
                .map(|updated_at| updated_at.timestamp() == entry.updated_at)
        })
        .unwrap_or(false);

    // Fylvo: a folder row without the server's file ID (see `case.rs`) gets it now. Any row
    // gets the ID of an entry that replaced its own on the server and looks the same.
    let known_id = inventory.and_then(|entry| entry.metadata.get(FILE_ID_KEY));
    let lacks_file_id = inventory.is_some() && known_id.is_none();
    let other_file_id = known_id.is_some_and(|id| *id != remote.id);

    if remote_is_dir {
        if !etag_match || !modify_date_match || lacks_file_id || other_file_id {
            plan.actions.push(SyncAction::UpdateInventoryFromRemote {
                path: path.clone(),
                remote: remote.clone(),
                invalidate_all: false,
            });
        }
        maybe_enqueue_walk_for_directory(path, mode, local, false, false, plan);
        return;
    }

    let only_row_differs = if modify_date_match {
        other_file_id
    } else {
        ONLY_DATE_CHANGED_IS_ROW_UPDATE
    };
    if etag_match && only_row_differs && local.in_sync() {
        plan.actions.push(SyncAction::UpdateInventoryFromRemote {
            path: path.clone(),
            remote: remote.clone(),
            invalidate_all: false,
        });
    } else if !etag_match || !modify_date_match {
        let both_changed = upload.refused && !etag_match;
        plan_file_actions(path, remote, local, read_only, both_changed, plan);
    } else if local_change_not_uploaded(local, inventory, read_only) {
        // Fylvo: the server has the version this file was changed from, so the change is
        // still to be uploaded. Before, a failed upload (for example refused for a moment
        // during a case rename on the server) stayed undone until the file changed again.
        plan.actions.push(SyncAction::QueueUpload {
            path: path.clone(),
            reason: UploadReason::NotUploaded,
        });
    }
}

/// Whether something with local content is at a path the sync planned from a state without it:
/// to create from the server (only a synced placeholder in sync may be taken over), or to update
/// a file that was in sync.
pub(super) fn appeared_meanwhile(local: &LocalFileInfo) -> bool {
    local.exists && !(local.is_placeholder() && local.in_sync())
}

/// Whether a local file with an inventory row holds a change that is not on the server: it is
/// no synced placeholder or not in sync. Not an online-only placeholder (no local bytes, so no
/// local change), not in a read-only drive (nothing can be uploaded there).
fn local_change_not_uploaded(
    local: &LocalFileInfo,
    inventory: Option<&FileMetadata>,
    read_only: bool,
) -> bool {
    inventory.is_some()
        && !read_only
        && (!local.is_placeholder() || (!local.in_sync() && !local.partial_on_disk()))
}

fn plan_entry_with_local_only(
    path: &PathBuf,
    mode: SyncMode,
    local: &LocalFileInfo,
    plan: &mut SyncPlan,
) {
    if !local.exists {
        return;
    }

    if local.is_directory {
        // Fylvo: only a placeholder folder that was never opened holds nothing local and can go
        // as a whole. Before, a normal folder (created here, not uploaded yet) was deleted
        // with all its files too.
        if local.is_placeholder() && !local.is_folder_populated() {
            plan.actions.push(SyncAction::DeleteLocalAndInventory {
                path: path.clone(),
                skip_if_not_empty: false,
            });
            return;
        }

        maybe_enqueue_walk_for_directory(path, mode, local, true, true, plan);
        if local.is_placeholder() {
            plan.actions.push(SyncAction::DeleteLocalAndInventory {
                path: path.clone(),
                skip_if_not_empty: true,
            });
        }
        plan.actions
            .push(SyncAction::CreateRemoteFolderIfExist { path: path.clone() });
        return;
    }

    if local.is_placeholder() && local.in_sync() {
        plan.actions.push(SyncAction::DeleteLocalAndInventory {
            path: path.clone(),
            skip_if_not_empty: false,
        });
        return;
    }

    plan.actions.push(SyncAction::QueueUpload {
        path: path.clone(),
        reason: UploadReason::RemoteMissing,
    });
}

fn plan_file_actions(
    path: &PathBuf,
    remote: &FileResponse,
    local: &LocalFileInfo,
    read_only: bool,
    both_changed: bool,
    plan: &mut SyncPlan,
) {
    if !local.is_placeholder() || !local.in_sync() {
        // Fylvo: in a read-only drive the local change can never be uploaded, and where the
        // server has another version it refused the upload. Keep the local change as a conflict
        // copy and take the server's version, instead of skipping it forever. Everywhere else
        // the upload decides: the server knows whether its version is the one this file was
        // changed from, the client may not (its own upload can be on the way).
        if read_only || both_changed {
            // Without all its bytes here it cannot be kept under another name.
            if both_changed && local.is_placeholder() && local.partial_on_disk() {
                return;
            }
            plan.actions.push(SyncAction::RenameLocalWithConflict {
                original: path.clone(),
                renamed: generate_conflict_path(path),
                changed_only: true,
            });
            plan.actions
                .push(SyncAction::CreatePlaceholderAndInventory {
                    path: path.clone(),
                    remote: remote.clone(),
                });
            return;
        }
        plan.actions.push(SyncAction::QueueUpload {
            path: path.clone(),
            reason: UploadReason::RemoteMismatch,
        });
        return;
    }

    let pinned = local.pinned();
    if pinned == PinState::Pinned {
        plan.actions.push(SyncAction::QueueDownload {
            path: path.clone(),
            remote: remote.clone(),
        });
    } else {
        plan.actions.push(SyncAction::UpdateInventoryFromRemote {
            path: path.clone(),
            remote: remote.clone(),
            invalidate_all: !local.partial_on_disk(),
        });
    }
}

fn maybe_enqueue_walk_for_directory(
    path: &PathBuf,
    parent_mode: SyncMode,
    local: &LocalFileInfo,
    force_diff: bool,
    immediate: bool,
    plan: &mut SyncPlan,
) {
    if !local.is_directory {
        return;
    }

    let timing = if immediate {
        WalkTiming::Immediate
    } else {
        WalkTiming::Deferred
    };

    if matches!(
        parent_mode,
        SyncMode::FullHierarchy | SyncMode::PathAndFirstLayer
    ) && (local.is_folder_populated() || !local.is_placeholder())
    {
        let mode = next_child_mode(parent_mode);
        insert_walk_request(path.clone(), mode, WalkReason::ModePropagation, timing, plan);
        return;
    }

    if force_diff && parent_mode == SyncMode::PathOnly {
        insert_walk_request(
            path.clone(),
            SyncMode::PathOnly,
            WalkReason::DiffTriggered,
            timing,
            plan,
        );
    }
}

pub(super) fn insert_walk_request(
    path: PathBuf,
    mode: SyncMode,
    reason: WalkReason,
    timing: WalkTiming,
    plan: &mut SyncPlan,
) {
    if plan
        .walk_requests
        .iter()
        .any(|request| request.path == path && request.mode == mode)
    {
        return;
    }

    plan.walk_requests.push(WalkRequest {
        path,
        mode,
        reason,
        timing,
    });
}

/// Fylvo: paths this plan deletes on this PC. A deletion that is followed by a new
/// placeholder at the same path (file became folder or the other way) is a replacement.
pub(super) fn doomed_local_paths(plan: &SyncPlan) -> Vec<PathBuf> {
    plan.actions
        .iter()
        .filter_map(|action| match action {
            SyncAction::DeleteLocalAndInventory { path, .. } => Some(path),
            _ => None,
        })
        .filter(|path| {
            !plan.actions.iter().any(|action| {
                matches!(action, SyncAction::CreatePlaceholderAndInventory { path: p, .. } if p == *path)
            })
        })
        .cloned()
        .collect()
}

/// Fylvo: the plan without any action or walk for the given paths.
pub(super) fn without_paths(plan: SyncPlan, paths: &[PathBuf]) -> SyncPlan {
    let keep = |path: &PathBuf| !paths.contains(path);
    SyncPlan {
        actions: plan
            .actions
            .into_iter()
            .filter(|action| keep(action.path()))
            .collect(),
        walk_requests: plan
            .walk_requests
            .into_iter()
            .filter(|walk| keep(&walk.path))
            .collect(),
    }
}

impl SyncAction {
    pub(super) fn path(&self) -> &PathBuf {
        match self {
            SyncAction::CreatePlaceholderAndInventory { path, .. }
            | SyncAction::UpdateInventoryFromRemote { path, .. }
            | SyncAction::QueueUpload { path, .. }
            | SyncAction::QueueDownload { path, .. }
            | SyncAction::DeleteLocalAndInventory { path, .. }
            | SyncAction::CreateRemoteFolderIfExist { path } => path,
            SyncAction::RenameLocalWithConflict { original, .. } => original,
        }
    }
}
