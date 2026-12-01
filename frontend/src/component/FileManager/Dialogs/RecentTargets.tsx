import { Box, Typography } from "@mui/material";
import { enqueueSnackbar } from "notistack";
import { useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { FileType } from "../../../api/explorer.ts";
import { clearSelected } from "../../../redux/fileManagerSlice.ts";
import { useAppDispatch } from "../../../redux/hooks.ts";
import { loadFolder } from "../../../redux/thunks/file.ts";
import { navigateToPath } from "../../../redux/thunks/filemanager.ts";
import { getRecentTargets, removeRecentTarget } from "../../../session/utils.ts";
import CrUri, { Filesystem } from "../../../util/uri.ts";
import { DefaultCloseAction } from "../../Common/Snackbar/snackbar.tsx";
import FileBadge from "../FileBadge.tsx";
import { FileManagerIndex } from "../FileManager.tsx";

const shownTargets = 5;

// Whether files of the source may go there at all; the server checks the rest.
const reachable = (source: CrUri, target: CrUri, isCopy: boolean) => {
  if (isCopy) {
    return source.fs() != Filesystem.connected || target.fs() != Filesystem.share;
  }
  return source.fs() == Filesystem.trash
    ? target.fs() == Filesystem.my
    : source.fs() == target.fs() && source.id() == target.id();
};

// Fylvo: the folders files were moved or copied to last. A click opens one in the folder picker.
const RecentTargets = ({ sourcePath, isCopy }: { sourcePath?: string; isCopy: boolean }) => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();
  const [gone, setGone] = useState<string[]>([]);

  const targets = useMemo(() => {
    if (!sourcePath) {
      return [];
    }
    const source = new CrUri(sourcePath);
    const here = source.is_search() ? undefined : source.toString();
    return getRecentTargets()
      .filter((r) => !gone.includes(r) && r != here && reachable(source, new CrUri(r), isCopy))
      .slice(0, shownTargets);
  }, [sourcePath, isCopy, gone]);

  // The destination shown in the picker, and what it is asked for.
  const destination = () =>
    dispatch((_dispatch, getState) => {
      const { fileManager, globalState } = getState();
      const { pure_path, selected } = fileManager[FileManagerIndex.selector];
      const question = globalState.pathSelectDialogOpen && globalState.pathSelectPromiseId;
      return JSON.stringify([question, pure_path, Object.keys(selected)]);
    });
  const clicks = useRef(0);

  const open = async (uri: string) => {
    const click = ++clicks.current;
    const before = destination();
    let usable = false;
    try {
      usable = !!(await dispatch(loadFolder(uri))).opt.showCreateFolder;
    } catch (e) {
      // Not there any more, or not allowed.
    }
    if (!usable) {
      removeRecentTarget(uri);
      setGone((g) => [...g, uri]);
      enqueueSnackbar({
        message: t("application:fileManager.recentGone"),
        variant: "warning",
        action: DefaultCloseAction,
      });
      return;
    }
    // Another destination was chosen meanwhile.
    if (click != clicks.current || destination() != before) {
      return;
    }
    dispatch(clearSelected({ index: FileManagerIndex.selector, value: undefined }));
    dispatch(navigateToPath(FileManagerIndex.selector, uri));
  };

  if (targets.length == 0) {
    return null;
  }
  return (
    <Box
      aria-label={t("application:fileManager.recentTargets")}
      sx={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 0.5, mb: 1, flexShrink: 0 }}
    >
      <Typography variant="body2" color="text.secondary" sx={{ mr: 0.5 }}>
        {t("application:fileManager.recentTargets")}
      </Typography>
      {targets.map((uri) => (
        <FileBadge
          key={uri}
          variant="outlined"
          sx={{ maxWidth: { xs: 160, sm: 200 } }}
          simplifiedFile={{ path: uri, type: FileType.folder }}
          onClick={() => open(uri)}
        />
      ))}
    </Box>
  );
};

export default RecentTargets;
