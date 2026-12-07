import { shellSurface } from "../../theme";
import {
  Box,
  Link,
  IconButton,
  List,
  Typography,
  Divider,
} from "@mui/material";
import {
  Folder as FolderIcon,
  FolderOpen as FolderOpenIcon,
  ErrorOutline as ErrorIcon,
  CheckCircle as CheckCircleIcon,
  Refresh as RefreshIcon,
} from "@mui/icons-material";
import { useCallback, useEffect, useRef, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { getCurrentWindow } from "@tauri-apps/api/window";
import { message } from "@tauri-apps/plugin-dialog";
import { platform } from "@tauri-apps/plugin-os";
import { useTranslation } from "react-i18next";
import Settings from "../../common/icons/Settings";
import FylvoLogo from "../../common/FylvoLogo";
import type { StatusSummary } from "./types";
import DriveChips from "./DriveChips";
import TaskItem from "./TaskItem";

export default function Popup() {
  const { t } = useTranslation();
  const [summary, setSummary] = useState<StatusSummary | null>(null);
  const [selectedDrive, setSelectedDrive] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const isFetchingRef = useRef(false);

  // Close window on blur (when it loses focus)
  useEffect(() => {
    let unlisten: () => void;
    const currentWindow = getCurrentWindow();

    currentWindow
      .onFocusChanged(({ payload: focused }) => {
        if (!focused) {
          currentWindow.close();
        }
      })
      .then((fn) => {
        unlisten = fn;
      });

    return () => {
      if (unlisten) {
        unlisten();
      }
    };
  }, []);

  // Fetch status summary
  const fetchSummary = useCallback(async () => {
    if (isFetchingRef.current) return;

    isFetchingRef.current = true;
    try {
      const result = await invoke<StatusSummary>("get_status_summary", {
        driveId: selectedDrive,
      });
      setSummary(result);
    } catch (error) {
      setSummary(null);
      console.error("Failed to fetch status summary:", error);
    } finally {
      isFetchingRef.current = false;
      setLoading(false);
    }
  }, [selectedDrive]);

  // Initial fetch and polling
  useEffect(() => {
    fetchSummary();

    const intervalId = setInterval(() => {
      fetchSummary();
    }, 1000);

    return () => {
      clearInterval(intervalId);
    };
  }, [fetchSummary]);

  const handleDriveSelect = (driveId: string | null) => {
    setSelectedDrive(driveId);
  };

  const handleAddDrive = async () => {
    try {
      await invoke("show_add_drive_window");
    } catch (error) {
      console.error("Failed to open add drive window:", error);
    }
  };

  const handleSettings = async () => {
    try {
      await invoke("show_settings_window");
    } catch (error) {
      console.error("Failed to open settings window:", error);
    }
  };

  const drives = summary?.drives ?? [];
  const selected = drives.find((drive) => drive.id === selectedDrive);
  const visibleDrives = selected ? [selected] : drives;
  const signIn = visibleDrives.find((drive) => drive.status === "credential_expired");
  const held = visibleDrives.some((drive) => drive.held_deletions.length > 0);
  const unavailable = visibleDrives.find((drive) => drive.status === "unavailable");
  const reconnecting = visibleDrives.some((drive) => drive.status === "event_push_lost" || drive.vfs?.online === false);
  const failed = summary?.failed_task;
  const finishedTasks = summary?.finished_tasks ?? [];
  const recent = failed && !finishedTasks.some((task) => task.id === failed.id)
    ? [failed, ...finishedTasks] : finishedTasks;
  const virtualFailed = visibleDrives.some((drive) => (drive.vfs?.changes_failed ?? 0) > 0);
  const hasActiveTasks = (summary?.active_tasks.length ?? 0) > 0;
  const hasFinishedTasks = recent.length > 0;
  let problem: { label: string; resolve?: () => void } | undefined;
  if (signIn) {
    problem = {
      label: t("settings.reauthorize"),
      resolve: () => void invoke("show_reauthorize_window", {
        driveId: signIn.id,
        siteUrl: signIn.instance_url,
        driveName: signIn.name,
      }),
    };
  } else if (held) {
    problem = { label: t("popup.deletionHeld"), resolve: handleSettings };
  } else if (failed) {
    problem = {
      label: t("popup.someFilesFailed"),
      resolve: () => document.getElementById(`task-${failed.id}`)?.scrollIntoView({ block: "center" }),
    };
  } else if (virtualFailed) {
    problem = { label: t("popup.someFilesFailed"), resolve: handleSettings };
  } else if (unavailable) {
    problem = {
      label: t(unavailable.mode === "drive" ? "settings.driveStatus.notMounted" : "settings.driveStatus.unavailable"),
      resolve: handleSettings,
    };
  } else if (reconnecting) {
    problem = { label: t("popup.reconnecting"), resolve: handleSettings };
  } else if (!summary && !loading) {
    problem = { label: t("popup.statusUnavailable"), resolve: fetchSummary };
  }
  const syncingCount = (summary?.active_tasks.length ?? 0) +
    visibleDrives.reduce((count, drive) => count + (drive.vfs?.changes_waiting ?? 0), 0);

  const openFolder = async (path: string) => {
    try {
      await invoke("open_recent_file", { path });
    } catch (error) {
      await message(String(error), { kind: "error" });
    }
  };

  return (
    <Box
      sx={{
        height: "100vh",
        display: "flex",
        flexDirection: "column",
        bgcolor: "background.paper",
        overflow: "hidden",
        // Windows frames the borderless popup; Linux draws no edge around it.
        border: platform() === "windows" ? 0 : 1,
        borderColor: "divider",
      }}
    >
      {/* Header */}
      <Box
        sx={{
          px: 2,
          pt: 1.5,
          pb: 1,
          borderBottom: 1,
          borderColor: "divider",
          backgroundColor: shellSurface,
        }}
      >
        {/* Top row: Logo and Settings */}
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            mb: 1.5,
          }}
        >
          <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
            <FylvoLogo height={28} />
          </Box>
          <Box>
            {(selected ?? (drives.length === 1 ? drives[0] : undefined)) && (
              <IconButton size="small" onClick={() => void openFolder((selected ?? drives[0]).sync_path)}
                aria-label={t("popup.openFolder")} title={t("popup.openFolder")}>
                <FolderOpenIcon fontSize="small" />
              </IconButton>
            )}
            <IconButton size="small" onClick={handleSettings} aria-label={t("settings.title")}>
              <Settings fontSize="small" />
            </IconButton>
          </Box>
        </Box>

        {/* Drive filter chips */}
        <DriveChips
          drives={summary?.drives ?? []}
          selectedDrive={selectedDrive}
          onDriveSelect={handleDriveSelect}
          onAddDrive={handleAddDrive}
        />
      </Box>

      {/* Task List */}
      <Box sx={{ flex: 1, overflow: "auto" }}>
        {loading ? (
          <Box
            sx={{
              display: "flex",
              justifyContent: "center",
              alignItems: "center",
              height: "100%",
            }}
          >
            <Typography variant="body2" color="text.secondary">
              {t("popup.loading", "Loading...")}
            </Typography>
          </Box>
        ) : !hasActiveTasks && !hasFinishedTasks ? (
          <Box
            sx={{
              display: "flex",
              flexDirection: "column",
              justifyContent: "center",
              alignItems: "center",
              height: "100%",
              gap: 1,
            }}
          >
            <FolderIcon sx={{ fontSize: 48, color: "text.disabled" }} />
            <Typography variant="body2" color="text.secondary">
              {t("popup.noActivity", "No recent activity")}
            </Typography>
          </Box>
        ) : (
          <List disablePadding>
            {/* Active Tasks */}
            {hasActiveTasks && (
              <>
                <Typography
                  variant="caption"
                  color="text.secondary"
                  sx={{
                    px: 2,
                    py: 1,
                    pb:0,
                    display: "block",
                    fontWeight: 600,
                    textTransform: "uppercase",
                  }}
                >
                  {t("popup.syncing", "Syncing")}
                </Typography>
                {summary?.active_tasks.map((task) => (
                  <TaskItem key={task.id} task={task} isActive />
                ))}
              </>
            )}

            {/* Divider between active and finished */}
            {hasActiveTasks && hasFinishedTasks && (
              <Divider sx={{ my: 1 }} />
            )}

            {/* Finished Tasks */}
            {hasFinishedTasks && (
              <>
                <Typography
                  variant="caption"
                  color="text.secondary"
                  sx={{
                    px: 2,
                    py: 1,
                    pb:0,
                    display: "block",
                    fontWeight: 600,
                    textTransform: "uppercase",
                  }}
                >
                  {t("popup.recent", "Recent")}
                </Typography>
                {recent.map((task) => (
                  <TaskItem key={task.id} task={task} />
                ))}
              </>
            )}
          </List>
        )}
      </Box>

      {(problem || drives.length > 0) && (
        <Box sx={{ px: 2, py: 1, borderTop: 1, borderColor: "divider", display: "flex", alignItems: "center", gap: 1 }}>
          {problem ? (
            <>
              <ErrorIcon sx={{ fontSize: 18, color: "warning.main" }} />
              <Link component="button" variant="caption" onClick={problem.resolve}>{problem.label}</Link>
            </>
          ) : syncingCount > 0 ? (
            <>
              <RefreshIcon sx={{ fontSize: 18, color: "primary.main" }} />
              <Typography variant="caption" color="text.secondary">
                {t("popup.syncingStatus", { count: syncingCount })}
              </Typography>
            </>
          ) : (
            <>
              <CheckCircleIcon sx={{ fontSize: 18, color: "success.main" }} />
              <Typography variant="caption" color="text.secondary">{t("popup.upToDate")}</Typography>
            </>
          )}
        </Box>
      )}
    </Box>
  );
}
