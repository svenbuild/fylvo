use super::*;

impl Mount {
    pub(super) async fn process_action(
        &self,
        action: &SyncAction,
        sync_root: &PathBuf,
        drive_id: &Uuid,
        aggregate_error: &mut SyncAggregateError,
    ) {
        match action {
            SyncAction::CreatePlaceholderAndInventory { path, remote } => {
                // Fylvo: Linux keeps every file local; a new file comes by its download, which
                // writes it and its row (`tasks/download.rs`). Folders are created below.
                // A row without a file: maybe the old name of a rename the watcher has not
                // reported yet. Wait for it before the old name comes back from the server.
                #[cfg(target_os = "linux")]
                if self.has_row(path)
                    && !crate::drive::watch_linux::rename_settled(path, self.parent_tracked(path), &self.command_tx)
                {
                    return;
                }
                #[cfg(target_os = "linux")]
                if remote.file_type != file_type::FOLDER {
                    if let Err(err) = self
                        .task_queue
                        .enqueue(TaskPayload::download(path.clone()))
                        .await
                    {
                        tracing::error!(target: "drive::sync", id = %self.id, path = %path.display(), error = ?err, "Failed to enqueue download task");
                        aggregate_error.push(path.clone(), anyhow::Error::from(err));
                    }
                    return;
                }
                let cr_placeholder =
                    CrPlaceholder::new(path.clone(), sync_root.clone(), drive_id.clone());
                // Fylvo: planned while nothing (or only a synced placeholder) was here. Something
                // with local content appeared since (Excel puts the new file in place a moment
                // after deleting the old one). Taking the server's entry for it would mark it in
                // sync with the server's size; plan the path again instead.
                if appeared_meanwhile(&cr_placeholder.local_file_info) {
                    self.plan_again(path);
                    return;
                }
                if let Err(err) = cr_placeholder
                    .with_remote_file(remote)
                    .commit(self.inventory.clone())
                {
                    tracing::error!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %path.display(),
                        error = ?err,
                        "Failed to create placeholder and inventory"
                    );
                    aggregate_error.push(path.clone(), err);
                } else if cfg!(target_os = "linux") && remote.file_type == file_type::FOLDER {
                    // Fylvo: Linux keeps everything local, so a new folder gets its content at
                    // once (Windows fills a placeholder folder when it is opened).
                    let _ = self.command_tx.send(MountCommand::Sync {
                        local_paths: vec![path.clone()],
                        mode: SyncMode::FullHierarchy,
                        user_initiated: false,
                    });
                }
            }
            SyncAction::UpdateInventoryFromRemote {
                path,
                remote,
                invalidate_all,
            } => {
                let mut cr_placeholder =
                    CrPlaceholder::new(path.clone(), sync_root.clone(), drive_id.clone());
                // Fylvo: planned for a file in sync. Changed here since (or replaced by a new
                // file, as Excel saves), the server's version must not be taken for it: plan the
                // path again. Windows also refuses the update itself if the file left the in-sync
                // state in between.
                if !remote.file_type.eq(&file_type::FOLDER) {
                    if appeared_meanwhile(&cr_placeholder.local_file_info) {
                        self.plan_again(path);
                        return;
                    }
                    cr_placeholder = cr_placeholder.with_verify_in_sync();
                }
                if let Err(err) = cr_placeholder
                    .with_invalidate_all_range(*invalidate_all)
                    .with_remote_file(remote)
                    .commit(self.inventory.clone())
                {
                    // Fylvo: Windows refused it because the file changed right now: that is
                    // the guard working, not a failure. The path is planned again.
                    let now = LocalFileInfo::from_path(path).unwrap_or_else(|_| LocalFileInfo::missing());
                    if !remote.file_type.eq(&file_type::FOLDER) && appeared_meanwhile(&now) {
                        self.plan_again(path);
                        return;
                    }
                    tracing::error!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %path.display(),
                        error = ?err,
                        "Failed to update inventory from remote"
                    );
                    aggregate_error.push(path.clone(), err);
                }
            }
            SyncAction::QueueUpload { path, reason } => {
                // A new file here: maybe the new name of a rename the watcher has not reported
                // yet. Wait for it before the file goes up a second time.
                #[cfg(target_os = "linux")]
                if matches!(reason, UploadReason::RemoteMissing) && !self.has_row(path) {
                    // A synced file moved here (its old name is gone): a move, not a new file.
                    if let Some(old) = self.moved_from(path) {
                        if let Err(e) = self.process_rename_linux(old, path.clone()).await {
                            tracing::warn!(target: "drive::sync", path = %path.display(), error = ?e, "Failed to handle the move");
                        }
                        return;
                    }
                    if !crate::drive::watch_linux::rename_settled(path, self.parent_tracked(path), &self.command_tx) {
                        return;
                    }
                }
                if crate::tasks::failed_recently(path) {
                    tracing::debug!(target: "drive::sync", id = %self.id, path = %path.display(), "Upload failed a moment ago, tried again later");
                    return;
                }
                tracing::info!(
                    target: "drive::sync",
                    id = %self.id,
                    path = %path.display(),
                    reason = ?reason,
                    "Queueing upload task"
                );

                if let Err(err) = self.enqueue_upload(TaskPayload::upload(path.clone())).await {
                    tracing::error!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %path.display(),
                        error = ?err,
                        "Failed to enqueue upload task"
                    );
                    aggregate_error.push(path.clone(), err);
                }
            }
            SyncAction::QueueDownload { path, remote:_ } => {
                tracing::info!(
                    target: "drive::sync",
                    id = %self.id,
                    path = %path.display(),
                    "Queueing download task"
                );

                // Cancel ongoing tasks
                let _ = self.task_queue.cancel_by_path(path.clone()).await;

                if let Err(err) = self
                    .task_queue
                    .enqueue(TaskPayload::download(path.clone()))
                    .await
                {
                    tracing::error!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %path.display(),
                        error = ?err,
                        "Failed to enqueue download task"
                    );
                    aggregate_error.push(path.clone(), anyhow::Error::from(err));
                }
            }
            SyncAction::DeleteLocalAndInventory {
                path,
                skip_if_not_empty,
            } => {
                if *skip_if_not_empty {
                    // Check if folder is not empty
                    if let Ok(entries) = std::fs::read_dir(path) {
                        if entries.count() > 0 {
                            tracing::info!(
                                target: "drive::sync",
                                id = %self.id,
                                path = %path.display(),
                                "Folder is empty, skipping deletion"
                            );
                            return;
                        }
                    }
                }

                tracing::info!(
                    target: "drive::sync",
                    id = %self.id,
                    path = %path.display(),
                    "Deleting local file/folder and inventory entry"
                );

                // Fylvo: block the watcher event before it can happen, so the deletion is not
                // sent back to the server.
                self.event_blocker
                    .register_once(&EventKind::Remove(RemoveKind::Any), path.clone());
                let cr_placeholder =
                    CrPlaceholder::new(path.clone(), sync_root.clone(), drive_id.clone());
                if let Err(err) = cr_placeholder.delete_placeholder(self.inventory.clone()) {
                    tracing::error!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %path.display(),
                        error = ?err,
                        "Failed to delete local file/folder and inventory entry"
                    );
                    // Nothing was removed, so a later deletion by the user must not be hidden.
                    if path.exists() {
                        self.event_blocker
                            .unregister_once(&EventKind::Remove(RemoveKind::Any), path);
                    }
                    aggregate_error.push(path.clone(), anyhow::Error::from(err));
                };
            }
            SyncAction::CreateRemoteFolderIfExist { path } => {
                if !path.exists() {
                    return;
                }
                #[cfg(target_os = "linux")]
                if !self.has_row(path)
                    && !crate::drive::watch_linux::rename_settled(path, self.parent_tracked(path), &self.command_tx)
                {
                    return;
                }
                tracing::info!(
                    target: "drive::sync",
                    id = %self.id,
                    path = %path.display(),
                    "Creating remote folder"
                );
                if let Err(err) = self.enqueue_upload(TaskPayload::upload(path.clone())).await {
                    tracing::error!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %path.display(),
                        error = ?err,
                        "Failed to enqueue upload task"
                    );
                    aggregate_error.push(path.clone(), err);
                }
            }
            SyncAction::RenameLocalWithConflict { original, renamed, changed_only } => {
                tracing::info!(
                    target: "drive::sync",
                    id = %self.id,
                    original = %original.display(),
                    renamed = %renamed.display(),
                    "Renaming local file to resolve conflict"
                );

                // Fylvo: queued transfers of the original path are stopped. Not while one runs: it
                // may be the one that brings both sides together, so nothing is done now. An
                // upload the server refuses again asks for this sync again.
                let tasks = match self.stop_tasks_under(original).await {
                    Ok(tasks) => tasks,
                    Err(err) => {
                        aggregate_error.push(original.clone(), err);
                        return;
                    }
                };
                if let Err(err) = self.prepare_conflict_copy(original, *changed_only) {
                    self.queue_tasks_again(&tasks, original, original).await;
                    aggregate_error.push(original.clone(), err);
                    return;
                }
                #[cfg(windows)]
                self.own_renames.register(original, renamed);

                // Fylvo: never replaces another file (an older conflict copy).
                #[cfg(target_os = "linux")]
                crate::drive::watch_linux::register_own_move(original, renamed);
                let moved = crate::drive::utils::move_no_replace(original, renamed);
                if let Err(err) = moved {
                    #[cfg(target_os = "linux")]
                    crate::drive::watch_linux::forget_own_move(original, renamed);
                    #[cfg(windows)]
                    self.own_renames.matches(original, renamed, true);
                    self.queue_tasks_again(&tasks, original, original).await;
                    tracing::error!(
                        target: "drive::sync",
                        id = %self.id,
                        original = %original.display(),
                        renamed = %renamed.display(),
                        error = ?err,
                        "Failed to rename local file"
                    );
                    aggregate_error.push(original.clone(), err);
                    return;
                }
                forget_conflict(original);
                self.forget_failures(original);
                if renamed.is_dir() {
                    let _ = self.command_tx.send(MountCommand::Sync {
                        local_paths: vec![renamed.clone()],
                        mode: SyncMode::FullHierarchy,
                        user_initiated: false,
                    });
                } else if let Err(e) = self.enqueue_upload(TaskPayload::upload(renamed.clone())).await {
                    tracing::warn!(target: "drive::sync", path = %renamed.display(), error = ?e, "Failed to enqueue upload of the conflict copy");
                }
                crate::utils::toast::send_conflict_toast(
                    &t!("conflictRenamed"),
                    &t!("newName", "name" => renamed.file_name().unwrap_or_default().to_string_lossy()),
                );
            }
        }
    }

    /// Fylvo: whether `original` can be moved aside as a conflict copy, as it is now.
    fn prepare_conflict_copy(&self, original: &Path, changed_only: bool) -> Result<()> {
        let current = LocalFileInfo::from_path(original)?;
        anyhow::ensure!(
            !changed_only || appeared_meanwhile(&current),
            "no change is left here, nothing to keep as a conflict copy"
        );
        if current.is_placeholder() && !current.is_directory {
            anyhow::ensure!(!current.partial_on_disk(), "a conflict copy needs the whole file here");
            #[cfg(windows)]
            crate::drive::placeholder::revert_placeholder(original)?;
        }
        Ok(())
    }
}
