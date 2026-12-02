import { Button } from "@mui/material";
import { useContext, useState } from "react";
import { useTranslation } from "react-i18next";
import { getFileList } from "../../../api/api.ts";
import { FileResponse } from "../../../api/explorer.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { downloadMultipleFiles } from "../../../redux/thunks/download.ts";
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
  const [loading, setLoading] = useState(false);
  const folder = list?.parent;
  if (fmIndex != FileManagerIndex.main || fs != Filesystem.share || !folder || list?.single_file_view) {
    return null;
  }
  // The top folder of a share cannot be packed itself, so then all in it is.
  const content = async (): Promise<FileResponse[]> => {
    if (!new CrUri(folder.path).is_root()) {
      return [folder];
    }
    const files: FileResponse[] = [];
    for (let page = 0, token: string | undefined; ; page++) {
      const res = await dispatch(
        getFileList({ uri: folder.path, page, page_size: list.props.max_page_size, next_page_token: token }),
      );
      files.push(...res.files);
      token = res.pagination.next_token;
      if (res.pagination.is_cursor ? !token : files.length >= (res.pagination.total_items ?? 0) || !res.files.length) {
        return files;
      }
    }
  };
  const download = async () => {
    setLoading(true);
    try {
      await dispatch(downloadMultipleFiles(await content()));
    } catch {
      // The error was shown already.
    } finally {
      setLoading(false);
    }
  };
  return (
    <Button
      variant="contained"
      size="small"
      disableElevation
      disabled={loading}
      startIcon={<Download />}
      onClick={download}
      sx={{ flexShrink: 0, whiteSpace: "nowrap" }}
    >
      {t("application:share.downloadAll")}
    </Button>
  );
};

export default ShareDownloadAll;
