use super::*;

/// Result of collecting child targets, including pre-fetched remote file info.
pub(super) struct CollectChildResult {
    /// All child paths (union of local and remote).
    pub(super) paths: Vec<PathBuf>,
    /// Pre-fetched remote file info keyed by local path.
    pub(super) remote_files: HashMap<PathBuf, FileResponse>,
}

impl Mount {
    pub(super) async fn fetch_local_file_infos(
        &self,
        paths: &[PathBuf],
    ) -> Result<HashMap<PathBuf, LocalFileInfo>> {
        if paths.is_empty() {
            return Ok(HashMap::new());
        }

        let targets: Vec<PathBuf> = paths.to_vec();
        let mut entries = HashMap::with_capacity(targets.len());
        for path in targets {
            let info = LocalFileInfo::from_path(&path)?;
            entries.insert(path, info);
        }

        Ok(entries)
    }

    pub(super) async fn fetch_remote_file_infos(
        &self,
        parent: &PathBuf,
        paths: &[PathBuf],
    ) -> Result<HashMap<PathBuf, FileResponse>> {
        if paths.is_empty() {
            return Ok(HashMap::new());
        }

        let (remote_base, sync_root) = {
            let config = self.config.read().await;
            (config.remote_path.clone(), config.sync_path.clone())
        };

        // Fylvo: server names are matched the way NTFS compares them, so a name that differs
        // only in case is found too. Keyed by the server's own spelling.
        let wanted: HashSet<String> = paths
            .iter()
            .filter_map(|path| path.file_name())
            .map(|name| disk_key(&name.to_string_lossy()))
            .collect();

        let parent_remote_uri =
            local_path_to_cr_uri(parent.clone(), sync_root.clone(), remote_base.clone())
                .with_context(|| {
                    format!("failed to map parent {} to remote uri", parent.display())
                })?;
        let parent_uri_str = parent_remote_uri.to_string();

        let mut remote_entries: HashMap<PathBuf, FileResponse> =
            HashMap::with_capacity(paths.len());
        let mut previous_response = None;

        loop {
            let response = match self
                .cr_client
                .list_files_all(
                    previous_response.as_ref(),
                    parent_uri_str.as_str(),
                    REMOTE_PAGE_SIZE,
                )
                .await
            {
                Ok(resp) => resp,
                Err(ApiError::ApiError { code, .. })
                    if code == ErrorCode::ParentNotExist as i32 =>
                {
                    // Fylvo: the synced folder itself is gone on the server. Do not read
                    // that as "everything was deleted".
                    if *parent == sync_root {
                        anyhow::bail!("the synced folder is missing on the server");
                    }
                    // A missing subfolder reads as "everything in it was deleted", but only if
                    // the synced folder itself is still there.
                    if !self.sync_root_exists().await? {
                        anyhow::bail!("the synced folder is missing on the server");
                    }
                    // Nor if the folder exists on the server spelled in another case (its local
                    // rename is still pending).
                    if self.server_has_case_variant(parent).await? {
                        anyhow::bail!("the folder exists on the server in another case");
                    }
                    tracing::debug!(
                        target: "drive::sync",
                        id = %self.id,
                        parent = %parent.display(),
                        "Remote parent directory missing during fetch"
                    );
                    return Ok(HashMap::new());
                }
                Err(err) => {
                    return Err(err.into());
                }
            };

            // The whole folder is read: a second spelling of a name may come on a later page.
            for file in &response.res.files {
                if wanted.contains(&disk_key(&file.name)) {
                    remote_entries.insert(parent.join(&file.name), file.clone());
                }
            }

            let has_more = response.more;
            previous_response = Some(response);

            if !has_more {
                break;
            }
        }

        Ok(remote_entries)
    }

    /// Fylvo: whether the local folder `path`, missing on the server, is there under another
    /// upper/lower case spelling of its name or of a folder above it.
    async fn server_has_case_variant(&self, path: &Path) -> Result<bool> {
        let (remote_base, sync_root) = {
            let config = self.config.read().await;
            (config.remote_path.clone(), config.sync_path.clone())
        };
        let mut missing = path;
        // Go up to the first folder the server can list.
        while let (Some(parent), Some(name)) = (missing.parent(), missing.file_name()) {
            if !parent.starts_with(&sync_root) {
                return Ok(false);
            }
            let parent_uri =
                local_path_to_cr_uri(parent.to_path_buf(), sync_root.clone(), remote_base.clone())?
                    .to_string();
            let name = disk_key(&name.to_string_lossy());
            let mut previous_response = None;
            loop {
                let response = match self
                    .cr_client
                    .list_files_all(previous_response.as_ref(), &parent_uri, REMOTE_PAGE_SIZE)
                    .await
                {
                    Ok(response) => response,
                    Err(ApiError::ApiError { code, .. })
                        if code == ErrorCode::ParentNotExist as i32 =>
                    {
                        break;
                    }
                    Err(err) => return Err(err.into()),
                };
                if response.res.files.iter().any(|file| disk_key(&file.name) == name) {
                    return Ok(true);
                }
                if !response.more {
                    return Ok(false);
                }
                previous_response = Some(response);
            }
            missing = parent;
        }
        Ok(false)
    }

    pub(super) async fn fetch_inventory_entries(
        &self,
        paths: &[PathBuf],
    ) -> Result<HashMap<PathBuf, FileMetadata>> {
        if paths.is_empty() {
            return Ok(HashMap::new());
        }

        let mut targets: Vec<String> = Vec::with_capacity(paths.len());
        for path in paths {
            match path.to_str() {
                Some(path_str) => targets.push(path_str.to_string()),
                None => {
                    tracing::warn!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %path.display(),
                        "Unable to convert path to UTF-8 for inventory lookup"
                    );
                }
            }
        }

        if targets.is_empty() {
            return Ok(HashMap::new());
        }

        let inventory = self.inventory.clone();
        let entries = task::spawn_blocking(move || -> Result<HashMap<PathBuf, FileMetadata>> {
            let targets: Vec<&str> = targets.iter().map(String::as_str).collect();
            Ok(inventory
                .query_by_paths(&targets)?
                .into_iter()
                .map(|entry| (PathBuf::from(&entry.local_path), entry))
                .collect())
        })
        .await??;

        Ok(entries)
    }

    pub(super) async fn collect_child_targets(&self, directory: &PathBuf) -> Result<CollectChildResult> {
        let dir_clone = directory.clone();
        let mut children = Vec::new();
        match fs::read_dir(&dir_clone) {
            Ok(entries) => {
                for entry in entries.flatten() {
                    children.push(entry.path());
                }
            }
            Err(err) if err.kind() == io::ErrorKind::NotFound => {}
            Err(err) => {
                return Err(err).context(format!(
                    "failed to enumerate local directory {}",
                    dir_clone.display()
                ));
            }
        };

        let (remote_children, remote_files) = self.list_remote_children(directory).await?;

        let matcher = self.ignore_matcher.read().await;
        let mut dedup: HashSet<PathBuf> = HashSet::new();
        for child in children.into_iter().chain(remote_children.into_iter()) {
            // Fylvo: a symlink or another file system here is never followed or synced, also not
            // a server entry of the same name (it would replace the link).
            #[cfg(target_os = "linux")]
            if crate::drive::local_linux::is_foreign(&child) {
                continue;
            }
            // Fylvo: a folder only on the server is a folder too (files-only ignore names).
            let ignored = match remote_files.get(&child) {
                Some(remote) if !child.exists() => {
                    matcher.is_match_as(&child, remote.file_type == file_type::FOLDER)
                }
                _ => matcher.is_match(&child),
            };
            if ignored {
                tracing::trace!(
                    target: "drive::sync",
                    id = %self.id,
                    path = %child.display(),
                    "Skipping ignored path during child collection"
                );
                continue;
            }
            dedup.insert(child);
        }
        drop(matcher);

        Ok(CollectChildResult {
            paths: dedup.into_iter().collect(),
            remote_files,
        })
    }

    /// Lists remote children and returns both the local paths and the file info map.
    async fn list_remote_children(
        &self,
        directory: &PathBuf,
    ) -> Result<(Vec<PathBuf>, HashMap<PathBuf, FileResponse>)> {
        let (remote_base, sync_root) = {
            let config = self.config.read().await;
            (config.remote_path.clone(), config.sync_path.clone())
        };

        let remote_dir_uri =
            match local_path_to_cr_uri(directory.clone(), sync_root.clone(), remote_base.clone()) {
                Ok(uri) => uri,
                Err(err) => {
                    tracing::warn!(
                        target: "drive::sync",
                        id = %self.id,
                        path = %directory.display(),
                        error = %err,
                        "Failed to map local directory to remote URI while walking"
                    );
                    return Ok((Vec::new(), HashMap::new()));
                }
            };
        let remote_dir_uri_str = remote_dir_uri.to_string();

        let remote_base_uri = match CrUri::new(&remote_base) {
            Ok(uri) => uri,
            Err(err) => {
                tracing::warn!(
                    target: "drive::sync",
                    id = %self.id,
                    remote_base = %remote_base,
                    error = %err,
                    "Failed to parse remote base URI while walking"
                );
                return Ok((Vec::new(), HashMap::new()));
            }
        };

        let mut previous_response = None;
        let mut children = Vec::new();
        let mut remote_files: HashMap<PathBuf, FileResponse> = HashMap::new();

        loop {
            let response = match self
                .cr_client
                .list_files_all(
                    previous_response.as_ref(),
                    remote_dir_uri_str.as_str(),
                    REMOTE_PAGE_SIZE,
                )
                .await
            {
                Ok(resp) => resp,
                Err(ApiError::ApiError { code, .. })
                    if code == ErrorCode::ParentNotExist as i32 =>
                {
                    // Fylvo: see fetch_remote_file_infos.
                    if *directory == sync_root {
                        anyhow::bail!("the synced folder is missing on the server");
                    }
                    if self.server_has_case_variant(directory).await? {
                        anyhow::bail!("the folder exists on the server in another case");
                    }
                    tracing::debug!(
                        target: "drive::sync",
                        id = %self.id,
                        directory = %directory.display(),
                        "Remote directory missing during walk"
                    );
                    return Ok((Vec::new(), HashMap::new()));
                }
                Err(err) => {
                    return Err(err.into());
                }
            };

            for file in &response.res.files {
                if is_symbolic_link(file) {
                    continue;
                }

                match CrUri::new(&file.path).and_then(|file_uri| {
                    remote_path_to_local_relative_path(&file_uri, &remote_base_uri)
                }) {
                    Ok(relative) => {
                        let mut local_path = sync_root.clone();
                        local_path.push(relative);
                        if local_path
                            .parent()
                            .map(|p| p == directory.as_path())
                            .unwrap_or(false)
                        {
                            children.push(local_path.clone());
                            remote_files.insert(local_path, file.clone());
                        }
                    }
                    Err(err) => {
                        tracing::warn!(
                            target: "drive::sync",
                            id = %self.id,
                            remote_path = %file.path,
                            error = %err,
                            "Failed to map remote child to local path"
                        );
                    }
                }
            }

            if !response.more {
                break;
            }

            previous_response = Some(response);
        }

        Ok((children, remote_files))
    }
}
