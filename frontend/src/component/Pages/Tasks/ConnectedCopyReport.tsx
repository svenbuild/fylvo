import { Alert, Box, Button, Stack, Typography } from "@mui/material";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { sendCancelConnectedCopy } from "../../../api/api.ts";
import { sendConnectedDisconnect } from "../../../api/connected.ts";
import { ConnectedChangedEvent } from "../../../api/request.ts";
import { TaskResponse, TaskStatus } from "../../../api/workflow.ts";
import { useAppDispatch } from "../../../redux/hooks.ts";
import { confirmOperation } from "../../../redux/thunks/dialog.ts";
import { useConnectedStorage } from "../../FileManager/Connected/useConnectedStorages.ts";

// Fylvo: the report of a copy between Fylvo and connected storages, and the way to stop a
// copy that runs. Every entry that was not copied is named with its reason, so nobody takes
// a file that was passed over for one that was copied.
const ConnectedCopyReport = ({ task }: { task: TaskResponse }) => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();
  const [stopping, setStopping] = useState(false);
  const report = task.summary?.props.connected_copy;
  // After "Move everything to Fylvo" the storage may no longer be needed: offered, never done.
  const [disconnecting, setDisconnecting] = useState(false);
  const movedIn = useConnectedStorage(task.status == TaskStatus.completed ? report?.storage : undefined);
  // Also a copy that waits for a place, or to be resumed.
  const running =
    task.status == TaskStatus.queued || task.status == TaskStatus.processing || task.status == TaskStatus.suspending;

  const stop = () => {
    dispatch(confirmOperation(t("setting.connectedCopyStopConfirm"))).then(() => {
      setStopping(true);
      dispatch(sendCancelConnectedCopy(task.id)).finally(() => setStopping(false));
    });
  };

  const disconnect = () => {
    if (!movedIn) {
      return;
    }
    dispatch(confirmOperation(t("connected.disconnectConfirm", { name: movedIn.name, account: movedIn.account }))).then(
      () => {
        setDisconnecting(true);
        dispatch(sendConnectedDisconnect(movedIn.id))
          // The list of storages is loaded again: the offer goes away with the storage.
          .then(() => window.dispatchEvent(new Event(ConnectedChangedEvent)))
          .finally(() => setDisconnecting(false));
      },
    );
  };

  return (
    <Stack spacing={1}>
      {running && (
        <Box>
          <Button variant="outlined" color="error" size="small" disabled={stopping} onClick={stop}>
            {t("setting.connectedCopyStop")}
          </Button>
        </Box>
      )}
      {report && !running && (
        <Typography variant="body2">
          {t("setting.connectedCopyCounts", {
            copied: report.copied,
            skipped: report.skipped,
            failed: report.failed,
          })}
        </Typography>
      )}
      {movedIn && (
        <Alert
          // Something was not copied: the offer stays, but nothing says everything is there.
          severity={report?.missed ? "warning" : "success"}
          action={
            <Button color="inherit" size="small" disabled={disconnecting} onClick={disconnect}>
              {t("setting.connectedMoveInDisconnect")}
            </Button>
          }
        >
          {t(report?.missed ? "setting.connectedMoveInPartly" : "setting.connectedMoveInDone")}
        </Alert>
      )}
      {report?.stopped && (
        <Alert severity={report.stopped == "full" ? "error" : "warning"}>
          {t(report.stopped == "full" ? "setting.connectedCopyEndedFull" : "setting.connectedCopyEndedStopped")}
        </Alert>
      )}
      {!!report?.notes?.length && (
        <Alert severity="info" icon={false}>
          <Stack spacing={0.5}>
            {report.notes.map((note, i) => (
              <Typography key={i} variant="body2" sx={{ wordBreak: "break-all" }}>
                <b>{t(`setting.connectedCopyReason.${note.reason}`, { defaultValue: note.reason })}</b>
                {": "}
                {decodeURIComponent(note.path.replace(/^cloudreve:\/\/[^/]*/, "")) || "/"}
              </Typography>
            ))}
            {!!report.notes_left && (
              <Typography variant="body2">{t("setting.connectedCopyMore", { num: report.notes_left })}</Typography>
            )}
          </Stack>
        </Alert>
      )}
    </Stack>
  );
};

export default ConnectedCopyReport;
