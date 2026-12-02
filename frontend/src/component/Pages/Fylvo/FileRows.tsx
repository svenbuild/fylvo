import { Box, ButtonBase, IconButton, Link, Tooltip, Typography } from "@mui/material";
import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { FileResponse, FileType } from "../../../api/explorer.ts";
import { hoverSurface } from "../../../fylvoTheme.ts";
import { useAppDispatch } from "../../../redux/hooks.ts";
import { loadViewers, openListedFile } from "../../../redux/thunks/file.ts";
import { navigateToPath } from "../../../redux/thunks/filemanager.ts";
import { sizeToString } from "../../../util";
import CrUri from "../../../util/uri.ts";
import TimeBadge from "../../Common/TimeBadge.tsx";
import FileIcon from "../../FileManager/Explorer/FileIcon.tsx";
import { FileManagerIndex } from "../../FileManager/FileManager.tsx";
import StarFilled from "../../Icons/StarFilled.tsx";

// Fylvo: a calm list of files for the start page and the favorites page. A click opens the file or
// folder; the name of the folder it is in leads there.

const folderOf = (file: FileResponse) => {
  try {
    const parent = new CrUri(file.path).parent();
    const elements = parent.elements();
    return elements.length ? { name: elements.join(" / "), path: parent.toString() } : undefined;
  } catch (e) {
    return undefined;
  }
};

const FolderLink = ({ file }: { file: FileResponse }) => {
  const dispatch = useAppDispatch();
  const folder = folderOf(file);
  if (!folder) {
    return null;
  }
  return (
    <>
      <Link
        component="button"
        type="button"
        variant="inherit"
        color="inherit"
        underline="hover"
        // Not the row it lies in.
        onMouseDown={(e) => e.stopPropagation()}
        onTouchStart={(e) => e.stopPropagation()}
        onKeyDown={(e) => e.stopPropagation()}
        onClick={(e) => {
          e.stopPropagation();
          dispatch(navigateToPath(FileManagerIndex.main, folder.path));
        }}
      >
        {folder.name}
      </Link>
      {file.type == FileType.file && " · "}
    </>
  );
};

export interface FileRowsProps {
  files: FileResponse[];
  onUnstar?: (file: FileResponse) => void;
}

const FileRows = ({ files, onUnstar }: FileRowsProps) => {
  const { t } = useTranslation("application");
  const dispatch = useAppDispatch();
  // The icons come with it.
  useEffect(() => {
    dispatch(loadViewers()).catch(() => undefined);
  }, [dispatch]);
  return (
    <Box sx={{ border: 1, borderColor: "divider", borderRadius: 1, overflow: "hidden" }}>
      {files.map((file, i) => (
        <Box
          key={file.id + file.path}
          sx={{
            display: "flex",
            alignItems: "center",
            borderTop: i == 0 ? "none" : 1,
            borderColor: "divider",
            "&:hover": { backgroundColor: (theme) => hoverSurface(theme) },
          }}
        >
          {/* The row button lies under the content, so the folder link is not a button inside a button. */}
          <Box sx={{ position: "relative", flexGrow: 1, minWidth: 0 }}>
            <ButtonBase
              aria-label={file.name}
              onClick={() => dispatch(openListedFile(file))}
              sx={{ position: "absolute", inset: 0 }}
            />
            <Box
              sx={{
                position: "relative",
                display: "flex",
                alignItems: "center",
                gap: 1,
                px: 1.5,
                py: 0.75,
                pointerEvents: "none",
                "& button": { pointerEvents: "auto" },
                "@media (pointer: coarse)": { py: 1.25 },
              }}
            >
              <FileIcon variant="small" file={file} sx={{ p: 0, display: "flex" }} iconProps={{ fontSize: "small" }} />
              <Box sx={{ minWidth: 0, flexGrow: 1 }}>
                <Typography variant="body2" noWrap>
                  {file.name}
                </Typography>
                <Typography variant="caption" color="text.secondary" noWrap component="div">
                  <FolderLink file={file} />
                  {file.type == FileType.file && sizeToString(file.size)}
                  {file.type == FileType.file && (
                    <>
                      {" · "}
                      <TimeBadge variant="inherit" datetime={file.updated_at} />
                    </>
                  )}
                </Typography>
              </Box>
            </Box>
          </Box>
          {onUnstar && (
            <Tooltip title={t("customize.unstar")}>
              <IconButton size="small" sx={{ mr: 1 }} onClick={() => onUnstar(file)}>
                <StarFilled fontSize="small" />
              </IconButton>
            </Tooltip>
          )}
        </Box>
      ))}
    </Box>
  );
};

export default FileRows;
