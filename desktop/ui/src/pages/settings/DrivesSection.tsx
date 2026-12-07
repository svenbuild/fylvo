import {
  Alert,
  Box,
  Button,
  Card,
  CardContent,
  Dialog,
  DialogActions,
  DialogContent,
  DialogTitle,
  Typography,
  LinearProgress,
  Stack,
  TextField,
  Tooltip,
  Link,
  Divider,
} from "@mui/material";
import {
  FolderOpen as FolderOpenIcon,
  LanguageRounded,
  FolderOpenRounded,
  Add as AddIcon,
  DeleteOutlineRounded,
  RefreshRounded,
  FilterListRounded,
} from "@mui/icons-material";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { invoke } from "@tauri-apps/api/core";
import { convertFileSrc } from "@tauri-apps/api/core";
import { openUrl } from "@tauri-apps/plugin-opener";
import type { DriveInfo, HeldDeletion } from "./types";
import {  SecondaryButton, SecondaryErrorButton } from "../../common/StyledComponent";
import { ask, message } from '@tauri-apps/plugin-dialog';
import DriveLetterRow from "./DriveLetterRow";
import VirtualDriveRow from "./VirtualDriveRow";
import { platform } from "@tauri-apps/plugin-os";

// Fylvo: drive letters exist only on Windows.
const hasDriveLetters = platform() === "windows";
// Fylvo: virtual drives exist only on Linux.
const isLinux = platform() === "linux";

interface DriveInfoResponse {
  id: string;
  name: string;
  instance_url: string;
  sync_path: string;
  icon_path?: string;
  raw_icon_path?: string;
  remote_path: string;
  enabled: boolean;
  user_id: string;
  status: string;
  start_error: string | null;
  capacity?: {
    total: number;
    used: number;
    label: string;
  };
  read_only: boolean;
  held_deletions: HeldDeletion[];
  drive_letter: string | null;
  drive_letter_state: DriveInfo["drive_letter_state"];
  mode: DriveInfo["mode"];
  vfs: DriveInfo["vfs"];
}

export default function DrivesSection() {
  const { t } = useTranslation();
  const [drives, setDrives] = useState<DriveInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const isFetchingRef = useRef(false);
  const [editingDriveId, setEditingDriveId] = useState<string | null>(null);
  const [patternsText, setPatternsText] = useState("");
  const [saving, setSaving] = useState(false);
  const [patternsError, setPatternsError] = useState<string | null>(null);
  // Fylvo: one answer at a time for a held deletion.
  const [resolving, setResolving] = useState(false);
  const [removing, setRemoving] = useState<string | null>(null);

  const fetchDrives = useCallback(async () => {
    if (isFetchingRef.current) return;

    isFetchingRef.current = true;
    try {
      const result = await invoke<DriveInfoResponse[]>("get_drives_info");
      setDrives(
        result.map((drive) => ({
          ...drive,
          status: drive.status as DriveInfo["status"],
        }))
      );
    } catch (error) {
      console.error("Failed to fetch drives:", error);
    } finally {
      isFetchingRef.current = false;
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    fetchDrives();
    // Fylvo: a held deletion can appear while the settings are open.
    const timer = setInterval(fetchDrives, 5000);
    return () => clearInterval(timer);
  }, [fetchDrives]);

  // Fylvo: the user's answer to a held mass deletion.
  const handleResolveDeletion = async (
    drive: DriveInfo,
    held: HeldDeletion,
    confirm: boolean,
  ) => {
    if (confirm) {
      const ok = await ask(
        t(`settings.heldDeletion.confirmQuestion.${held.side}`, { count: held.count }),
        {
          title: t("settings.heldDeletion.confirm"),
          kind: "warning",
          okLabel: t("settings.heldDeletion.confirm"),
          cancelLabel: t("settings.cancel"),
        },
      );
      if (!ok) return;
    }
    setResolving(true);
    try {
      await invoke("resolve_held_deletion", {
        driveId: drive.id,
        side: held.side,
        version: held.version,
        confirm,
      });
    } catch (error) {
      console.error("Failed to resolve held deletion:", error);
      await message(String(error), { kind: "error" });
    } finally {
      setResolving(false);
    }
    await fetchDrives();
  };

  const handleDelete = async (driveId: string, driveName: string) => {
    const confirmed = await ask(t("settings.deleteDriveConfirm", { name: driveName }), {
      title: t("settings.deleteDrive"),
      kind: "warning",
      okLabel: t("settings.deleteDrive"),
      cancelLabel: t("settings.cancel"),
    });

    if (!confirmed) return;

    await removeDrive(driveId, driveName, false);
  };

  // Fylvo: files that did not reach the server are named first. The drive can always go.
  const removeDrive = async (driveId: string, driveName: string, force: boolean) => {
    setRemoving(driveId);
    let problem = "";
    try {
      const open = await invoke<string[]>("remove_drive", { driveId, force });
      if (open.length > 0) {
        const more = open.length > 10 ? `\n${t("settings.moreFiles", { n: open.length - 10 })}` : "";
        problem = t("settings.filesNotUploaded", { files: open.slice(0, 10).join("\n") + more });
      }
    } catch (error) {
      problem = String(error);
    } finally {
      setRemoving(null);
      await fetchDrives();
    }
    if (!problem) return;
    if (force) {
      await message(problem, { kind: "error" });
    } else {
      await askToRemove(driveId, driveName, problem);
    }
  };

  const askToRemove = async (driveId: string, driveName: string, problem: string) => {
    const anyway = await ask(`${problem}\n\n${t("settings.disconnectAnywayConfirm", { name: driveName })}`, {
      title: t("settings.deleteDrive"),
      kind: "warning",
      okLabel: t("settings.disconnectAnyway"),
      cancelLabel: t("settings.cancel"),
    });
    if (anyway) await removeDrive(driveId, driveName, true);
  };

  const handleReauthorize = async (drive: DriveInfo) => {
    try {
      await invoke("show_reauthorize_window", {
        driveId: drive.id,
        siteUrl: drive.instance_url,
        driveName: drive.name,
      });
    } catch (error) {
      console.error("Failed to open reauthorize window:", error);
    }
  };

  const handleOpenFolder = async (path: string) => {
    try {
      await invoke("show_file_in_explorer", { path });
    } catch (error) {
      console.error("Failed to open folder:", error);
    }
  };

  const handleOpenSite = async (url: string) => {
    try {
      await openUrl(url);
    } catch (error) {
      console.error("Failed to open site:", error);
    }
  };

  const handleAddDrive = async () => {
    try {
      await invoke("show_add_drive_window");
    } catch (error) {
      console.error("Failed to open add drive window:", error);
    }
  };

  const handleEditIgnorePatterns = async (driveId: string) => {
    try {
      const patterns = await invoke<string[]>("get_ignore_patterns", { driveId });
      setPatternsText(patterns.join("\n"));
      setPatternsError(null);
      setEditingDriveId(driveId);
    } catch (error) {
      console.error("Failed to get ignore patterns:", error);
    }
  };

  const handleSavePatterns = async () => {
    if (!editingDriveId) return;
    setSaving(true);
    setPatternsError(null);
    try {
      const patterns = patternsText
        .split("\n")
        .map((line) => line.trimEnd())
        .filter((line) => line.length > 0);
      await invoke("set_ignore_patterns", {
        driveId: editingDriveId,
        patterns,
      });
      setEditingDriveId(null);
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      setPatternsError(message);
    } finally {
      setSaving(false);
    }
  };

  const handleCloseDialog = () => {
    setEditingDriveId(null);
    setPatternsText("");
    setPatternsError(null);
    setSaving(false);
  };

  const getStatusColor = (status: DriveInfo["status"]) => {
    switch (status) {
      case "active":
        return "success.main";
      case "event_push_lost":
      case "unavailable":
        return "warning.main";
      case "credential_expired":
        return "error.main";
      default:
        return "text.disabled";
    }
  };

  const getFolderName = (path: string) => {
    const parts = path.replace(/\\/g, "/").split("/");
    return parts[parts.length - 1] || path;
  };

  const getStatusLabel = (drive: DriveInfo) => {
    // Fylvo: a virtual drive has no sync folder; it could not be mounted.
    if (drive.status === "unavailable" && drive.mode === "drive") {
      return t("settings.driveStatus.notMounted");
    }
    switch (drive.status) {
      case "active":
        return t("settings.driveStatus.active");
      case "event_push_lost":
        return t("settings.driveStatus.eventPushLost");
      case "credential_expired":
        return t("settings.driveStatus.credentialExpired");
      case "unavailable":
        return t("settings.driveStatus.unavailable");
      default:
        return drive.status;
    }
  };

  if (loading) {
    return (
      <Box>
      </Box>
    );
  }

  return (
    <Box>
      {drives.length === 0 ? (
        <Typography variant="body2" color="text.secondary">
          {t("settings.noDrives")}
        </Typography>
      ) : (
        <Stack spacing={2}>
          {drives.map((drive) => (
            <Card key={drive.id} variant="outlined">
              <CardContent sx={{ pb: "16px!important" }}>
                <Box
                  sx={{
                    display: "flex",
                    alignItems: "flex-start",
                    gap: 2,
                  }}
                >
                  {/* Drive Icon */}
                  <Box
                    sx={{
                      width: 48,
                      height: 48,
                      borderRadius: 1,
                      overflow: "hidden",
                      flexShrink: 0,
                      bgcolor: "action.hover",
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "center",
                    }}
                  >
                    {drive.raw_icon_path ? (
                      <img
                        src={convertFileSrc(drive.raw_icon_path)}
                        alt=""
                        style={{ width: 40, height: 40, objectFit: "contain" }}
                      />
                    ) : (
                      <FolderOpenIcon sx={{ fontSize: 32, color: "text.secondary" }} />
                    )}
                  </Box>

                  {/* Drive Info */}
                  <Box sx={{ flex: 1, minWidth: 0 }}>
                    {/* Name and Status */}
                    <Box
                      sx={{
                        display: "flex",
                        alignItems: "center",
                        justifyContent: "space-between",
                        flexWrap: "wrap",
                        columnGap: 1,
                        mb: 1,
                      }}
                    >
                      <Typography variant="body1" fontWeight={600} noWrap sx={{ minWidth: 0 }}>
                        {drive.name}
                      </Typography>
                      <Box
                        sx={{
                          display: "flex",
                          alignItems: "center",
                          gap: 0.5,
                          whiteSpace: "nowrap",
                        }}
                      >
                        <Box
                          sx={{
                            width: 8,
                            height: 8,
                            borderRadius: "50%",
                            bgcolor: getStatusColor(drive.status),
                          }}
                        />
                        <Typography variant="caption" color="text.secondary">
                          {getStatusLabel(drive)}
                        </Typography>
                      </Box>
                    </Box>

                    {/* Site URL */}
                    <Tooltip
                      title={drive.remote_path.replace(/^cloudreve:\/\//, "")}
                      placement="bottom-start"
                    >
                      <Box
                        sx={{
                          display: "flex",
                          alignItems: "center",
                          gap: 0.75,
                          mb: 0.5,
                        }}
                      >
                        <LanguageRounded
                          sx={{ fontSize: 16, color: "text.secondary" }}
                        />
                        <Link
                          component="button"
                          variant="caption"
                          color="text.secondary"
                          underline="hover"
                          onClick={() => handleOpenSite(drive.instance_url)}
                          sx={{
                            textAlign: "left",
                            overflow: "hidden",
                            textOverflow: "ellipsis",
                            whiteSpace: "nowrap",
                          }}
                        >
                          {drive.instance_url}
                        </Link>
                      </Box>
                    </Tooltip>

                    {/* Folder Path */}
                    <Tooltip title={drive.sync_path} placement="bottom-start">
                      <Box
                        sx={{
                          display: "flex",
                          alignItems: "center",
                          gap: 0.75,
                          mb: 1.5,
                        }}
                      >
                        <FolderOpenRounded
                          sx={{ fontSize: 16, color: "text.secondary" }}
                        />
                        <Link
                          component="button"
                          variant="caption"
                          color="text.secondary"
                          underline="hover"
                          onClick={() => handleOpenFolder(drive.sync_path)}
                          sx={{
                            textAlign: "left",
                            overflow: "hidden",
                            textOverflow: "ellipsis",
                            whiteSpace: "nowrap",
                          }}
                        >
                          {getFolderName(drive.sync_path)}
                        </Link>
                      </Box>
                    </Tooltip>

                    {/* Storage Usage */}
                    {drive.capacity && (
                      <Box sx={{ mb: 1 }}>
                        <Box
                          sx={{
                            display: "flex",
                            justifyContent: "space-between",
                            mb: 0.5,
                          }}
                        >
                          <Typography variant="caption" color="text.secondary">
                            {t("settings.storage")}
                          </Typography>
                          <Typography variant="caption" color="text.secondary">
                            {drive.capacity.label}
                          </Typography>
                        </Box>
                        <LinearProgress
                          variant="determinate"
                          value={
                            drive.capacity.total > 0
                              ? (drive.capacity.used / drive.capacity.total) * 100
                              : 0
                          }
                          sx={{ height: 6, borderRadius: 1 }}
                        />
                      </Box>
                    )}

                    {/* Fylvo: the sync folder is missing, or another folder is in its place */}
                    {drive.mode !== "drive" && drive.status === "unavailable" && (
                      <Typography variant="caption" color="text.secondary" component="p">
                        {t("settings.driveStatus.unavailableHint")}
                      </Typography>
                    )}
                    {drive.mode === "drive" && drive.status === "unavailable" && drive.start_error && (
                      <Typography variant="caption" color="error" component="p">
                        {drive.start_error}
                      </Typography>
                    )}

                    {/* Fylvo: read-only shared folder */}
                    {drive.read_only && (
                      <Typography variant="caption" color="text.secondary" component="p">
                        {t("settings.readOnlyHint")}
                      </Typography>
                    )}
                  </Box>
                </Box>

                {hasDriveLetters && drive.status !== "unavailable" && <DriveLetterRow drive={drive} onChanged={fetchDrives} />}
                {drive.mode === "drive" && <VirtualDriveRow drive={drive} onChanged={fetchDrives} />}

                {/* Fylvo: held mass deletions */}
                {drive.held_deletions?.map((held) => (
                  <Alert
                    key={held.side}
                    severity="warning"
                    sx={{ mt: 2 }}
                  >
                    {t(`settings.heldDeletion.message.${held.side}`, { count: held.count })}
                    <Stack direction="row" spacing={1} sx={{ mt: 1 }}>
                      <SecondaryErrorButton
                        size="small"
                        disabled={resolving}
                        onClick={() => handleResolveDeletion(drive, held, true)}
                      >
                        {t("settings.heldDeletion.confirm")}
                      </SecondaryErrorButton>
                      <SecondaryButton
                        size="small"
                        disabled={resolving}
                        onClick={() => handleResolveDeletion(drive, held, false)}
                      >
                        {t(`settings.heldDeletion.cancel.${held.side}`)}
                      </SecondaryButton>
                    </Stack>
                  </Alert>
                ))}

                {/* Action Footer */}
                <Divider sx={{ my: 2, mx: -2 }} />
                <Box
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    flexWrap: "wrap",
                    gap: 1,
                    "& .MuiButton-root": { whiteSpace: "nowrap" },
                  }}
                >
                  {drive.status === "credential_expired" && (
                    <SecondaryButton
                      size="small"
                      startIcon={<RefreshRounded />}
                      onClick={() => handleReauthorize(drive)}
                    >
                      {t("settings.reauthorize")}
                    </SecondaryButton>
                  )}

                  {drive.mode !== "drive" && drive.status !== "unavailable" && (
                    <SecondaryButton
                      size="small"
                      startIcon={<FilterListRounded />}
                      onClick={() => handleEditIgnorePatterns(drive.id)}
                    >
                      {t("settings.ignorePatterns")}
                    </SecondaryButton>
                  )}

                  <SecondaryErrorButton
                    size="small"
                    color="error"
                    sx={{ ml: "auto" }}
                    startIcon={<DeleteOutlineRounded />}
                    disabled={removing !== null && removing !== drive.id}
                    onClick={() =>
                      removing === drive.id
                        ? askToRemove(drive.id, drive.name, t("settings.finishingUploads"))
                        : handleDelete(drive.id, drive.name)
                    }
                  >
                    {removing === drive.id ? t("settings.finishingUploads") : t("settings.deleteDrive")}
                  </SecondaryErrorButton>
                </Box>
              </CardContent>
            </Card>
          ))}
        </Stack>
      )}

      <Stack direction="row" spacing={1} sx={{ mt: 2 }}>
        <SecondaryButton startIcon={<AddIcon />} onClick={handleAddDrive}>
          {t("popup.newDrive")}
        </SecondaryButton>
        {/* Fylvo (Linux): one click to also get the files as a drive (files loaded when opened). */}
        {isLinux && drives.some((d) => d.mode !== "drive") && !drives.some((d) => d.mode === "drive") && (
          <SecondaryButton onClick={handleAddDrive}>
            {t("settings.vfs.mountAsDrive")}
          </SecondaryButton>
        )}
      </Stack>

      <Dialog
        open={editingDriveId !== null}
        onClose={handleCloseDialog}
        maxWidth="sm"
        fullWidth
      >
        <DialogTitle>{t("settings.ignorePatternsTitle")}</DialogTitle>
        <DialogContent>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
            {t("settings.ignorePatternsDescription")}
          </Typography>
          {patternsError && (
            <Alert severity="error" sx={{ mb: 2 }}>
              {t("settings.ignorePatternsError", { message: patternsError })}
            </Alert>
          )}
          <TextField
            multiline
            fullWidth
            rows={8}
            value={patternsText}
            onChange={(e) => setPatternsText(e.target.value)}
            placeholder={t("settings.ignorePatternsPlaceholder")}
            variant="outlined"
            slotProps={{
              input: {
                sx: { fontFamily: "monospace", fontSize: 13 },
              },
            }}
          />
        </DialogContent>
        <DialogActions>
          <Button onClick={handleCloseDialog}>
            {t("settings.cancel")}
          </Button>
          <Button
            onClick={handleSavePatterns}
            disabled={saving}
            variant="contained"
          >
            {t("settings.save")}
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  );
}
