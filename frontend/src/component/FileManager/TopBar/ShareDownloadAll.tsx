import { Button, IconButton, Tooltip, useMediaQuery } from "@mui/material";
import { useContext, useState } from "react";
import { useTranslation } from "react-i18next";
import { getFileList } from "../../../api/api.ts";
import { FileResponse, NavigatorCapability } from "../../../api/explorer.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { downloadMultipleFiles } from "../../../redux/thunks/download.ts";
import Boolset from "../../../util/boolset.ts";
import CrUri, { Filesystem } from "../../../util/uri.ts";
import Download from "../../Icons/Download.tsx";
import { FileManagerIndex } from "../FileManager.tsx";
import { FmIndexContext } from "../FmIndexContext.tsx";

// Fylvo: in a shared folder, one button downloads the open folder with all in it as a ZIP.
const ShareDownloadAll = () => {
  const { t } = useTranslation();
  const fmIndex = useContext(FmIndexContext);
  const dispatch = useAppDispatch();
  const fs = useAppSelector((state) => state.fileManager[fmIndex].current_fs);
  const list = useAppSelector((state) => state.fileManager[fmIndex].list);
  // While another folder loads, list is still the one before.
  const listLoading = useAppSelector((state) => state.fileManager[fmIndex].loading);
  // After a folder failed to open, list is still the one before (as long as the error shows).
  const listError = useAppSelector((state) => state.fileManager[fmIndex].showError);
  const path = useAppSelector((state) => state.fileManager[fmIndex].path);
  // Room for the label besides the folder name.
  const narrow = useMediaQuery("(max-width: 359.95px)");
  const [loading, setLoading] = useState(false);
  const folder = list?.parent;
  if (
    fmIndex != FileManagerIndex.main ||
    fs != Filesystem.share ||
    !folder ||
    listError ||
    // A search shows some of the folder, the button would download all of it.
    (path && new CrUri(path).is_search()) ||
    list.single_file_view ||
    !new Boolset(list.props.capability).enabled(NavigatorCapability.download_file) ||
    (!list.files.length && !list.pagination.next_token)
  ) {
    return null;
  }
  // The top folder of a share cannot be packed itself, so then all in it is.
  const content = async (): Promise<FileResponse[]> => {
    if (!new CrUri(folder.path).is_root()) {
      return [folder];
    }
    const files = new Map<string, FileResponse>();
    for (let page = 0, token: string | undefined; ; page++) {
      const res = await dispatch(
        getFileList({ uri: folder.path, page, page_size: list.props.max_page_size, next_page_token: token }, false),
      );
      // Paging by number can return an entry twice while files change.
      res.files.forEach((f) => files.set(f.path, f));
      token = res.pagination.next_token;
      if (res.pagination.is_cursor ? !token : files.size >= (res.pagination.total_items ?? 0) || !res.files.length) {
        return [...files.values()];
      }
    }
  };
  const download = async () => {
    setLoading(true);
    try {
      const files = await content();
      if (files.length) {
        await dispatch(downloadMultipleFiles(files));
      }
    } catch {
      // The error was shown already.
    } finally {
      setLoading(false);
    }
  };
  const label = t("application:share.downloadAll");
  if (narrow) {
    return (
      <Tooltip title={label}>
        <span>
          <IconButton
            aria-label={label}
            color="primary"
            size="small"
            disabled={loading || listLoading}
            onClick={download}
          >
            <Download fontSize="small" />
          </IconButton>
        </span>
      </Tooltip>
    );
  }
  return (
    <Button
      variant="contained"
      size="small"
      disableElevation
      disabled={loading || listLoading}
      startIcon={<Download />}
      onClick={download}
      sx={{ flexShrink: 0, whiteSpace: "nowrap" }}
    >
      {label}
    </Button>
  );
};

export default ShareDownloadAll;
