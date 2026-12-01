import {
  Box,
  IconButton,
  LinearProgress,
  Link,
  Stack,
  ToggleButton,
  ToggleButtonGroup,
  Tooltip,
  Typography,
} from "@mui/material";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { FileResponse, FileType } from "../../../api/explorer.ts";
import { getSpace, SpaceItem, SpaceList, SpaceResponse } from "../../../api/space.ts";
import { hoverSurface } from "../../../fylvoTheme.ts";
import { defaultTrashPath } from "../../../hooks/useNavigation.tsx";
import { useAppDispatch } from "../../../redux/hooks.ts";
import { navigateToPath } from "../../../redux/thunks/filemanager.ts";
import { sizeToString } from "../../../util";
import CrUri from "../../../util/uri.ts";
import TimeBadge from "../../Common/TimeBadge.tsx";
import FileIcon from "../../FileManager/Explorer/FileIcon.tsx";
import { FileManagerIndex } from "../../FileManager/FileManager.tsx";
import { categoryPath } from "../../FileManager/TreeView/CustomSidebar.tsx";
import ArrowClockwiseFilled from "../../Icons/ArrowClockwiseFilled.tsx";
import FolderArrowRightOutlined from "../../Icons/FolderArrowRightOutlined.tsx";
import DuplicateList from "./DuplicateList.tsx";
import { StorageBar, StorageBlock, StoragePart } from "./StorageSetting.tsx";

// Fylvo: shows what needs space and leads there; deleting is done in the files.

const colors: Record<string, string> = {
  image: "#3b82f6",
  video: "#8b5cf6",
  audio: "#ec4899",
  document: "#f59e0b",
  archive: "#a16207",
  other: "#64748b",
  versions: "#14b8a6",
  previews: "#84cc16",
  uploads: "#06b6d4",
  trash: "#ef4444",
  uncounted: "#94a3b8",
};

const labels: Record<string, string> = {
  image: "navbar.photos",
  video: "navbar.videos",
  audio: "navbar.music",
  document: "navbar.documents",
  trash: "navbar.trash",
};

const categories = ["image", "video", "audio", "document"];

// Where the folder of the entry is, for people.
const folderOf = (item: SpaceItem) => new CrUri(item.path).parent();

const asFile = (item: SpaceItem, type: number): FileResponse => ({ ...item, type, created_at: "", updated_at: "" });

const SpaceSetting = () => {
  const { t } = useTranslation("application");
  const dispatch = useAppDispatch();
  const [list, setList] = useState<SpaceList>("folders");
  const [data, setData] = useState<SpaceResponse | undefined>();
  const [loading, setLoading] = useState(false);

  // Asks until it is counted; only for the latest call, and not after the page is left.
  const latest = useRef(0);
  const load = useCallback(
    async (refresh: boolean) => {
      const request = ++latest.current;
      setLoading(true);
      try {
        let res = await dispatch(getSpace(refresh));
        while (res.counting && request == latest.current) {
          res = await dispatch(getSpace(false));
        }
        if (request == latest.current) {
          setData(res);
        }
      } catch (e) {
        // Shown by the request.
      }
      if (request == latest.current) {
        setLoading(false);
      }
    },
    [dispatch],
  );

  useEffect(() => {
    load(false);
    return () => {
      latest.current++;
    };
  }, [load]);

  const open = (path: string) => dispatch(navigateToPath(FileManagerIndex.main, path));

  const parts =
    data?.parts.filter((p) => p.size != 0 || p.files > 0 || (p.kind == "trash" && data.trash_partial)) ?? [];
  const sum = parts.reduce((total, p) => total + p.size, 0);
  const label = (kind: string) => t(labels[kind] ?? `space.${kind}`);

  return (
    <Stack spacing={3}>
      <Box aria-busy={loading}>
        <Box sx={{ display: "flex", alignItems: "center", mb: 1 }}>
          <Typography variant="h6" sx={{ flexGrow: 1, fontVariantNumeric: "tabular-nums" }}>
            {data ? t("space.used", { size: sizeToString(data.used) }) : t("space.counting")}
            {data && (
              <Typography component="span" variant="caption" color="text.secondary">
                {" · " + t("space.countedAt") + " "}
                <TimeBadge variant="inherit" datetime={data.calculated_at} />
              </Typography>
            )}
          </Typography>
          <Tooltip title={t("fileManager.refresh")}>
            <span>
              <IconButton aria-label={t("fileManager.refresh")} disabled={loading} onClick={() => load(true)}>
                <ArrowClockwiseFilled fontSize="small" />
              </IconButton>
            </span>
          </Tooltip>
        </Box>
        <StorageBar aria-hidden>
          {parts
            .filter((p) => p.size > 0)
            .map((p) => (
              <StoragePart key={p.kind} sx={{ backgroundColor: colors[p.kind], width: `${(p.size / sum) * 100}%` }} />
            ))}
        </StorageBar>
        <Box sx={{ height: 4, mt: 0.5 }}>{loading && <LinearProgress sx={{ height: 2 }} />}</Box>
        <Box component="ul" sx={{ listStyle: "none", p: 0, m: 0 }}>
          {parts.map((p) => (
            <Box
              component="li"
              key={p.kind}
              sx={{ display: "flex", alignItems: "center", gap: 1, minHeight: 34, flexWrap: "wrap" }}
            >
              <StorageBlock sx={{ backgroundColor: colors[p.kind], flexShrink: 0, m: 0 }} />
              <Typography variant="body2" sx={{ flexGrow: 1 }}>
                {categories.includes(p.kind) ? (
                  <Link component="button" variant="body2" color="inherit" onClick={() => open(categoryPath(p.kind))}>
                    {label(p.kind)}
                  </Link>
                ) : p.kind == "trash" ? (
                  <Link component="button" variant="body2" color="inherit" onClick={() => open(defaultTrashPath)}>
                    {label(p.kind)}
                  </Link>
                ) : (
                  label(p.kind)
                )}
                {p.kind == "trash" && data?.trash_partial && (
                  <Typography component="span" variant="caption" color="text.secondary">
                    {" · " + t("space.trashPartial")}
                  </Typography>
                )}
                {p.files > 0 && (
                  <Typography component="span" variant="caption" color="text.secondary">
                    {" · " + t("space.files", { count: p.files })}
                  </Typography>
                )}
              </Typography>
              <Typography variant="body2" sx={{ fontVariantNumeric: "tabular-nums", minWidth: 76, textAlign: "right" }}>
                {sizeToString(p.size)}
              </Typography>
            </Box>
          ))}
        </Box>
      </Box>

      <Box>
        <ToggleButtonGroup
          size="small"
          exclusive
          value={list}
          onChange={(_e, value) => value && setList(value)}
          sx={{ mb: 1, flexWrap: "wrap" }}
        >
          {(["folders", "files", "versions"] as SpaceList[]).map((value) => (
            <ToggleButton key={value} value={value}>
              {t(`space.list_${value}`)}
            </ToggleButton>
          ))}
        </ToggleButtonGroup>
        <Box component="ul" sx={{ listStyle: "none", p: 0, m: 0, border: 1, borderColor: "divider", borderRadius: 1 }}>
          {data?.[list].map((item, i) => (
            <Box
              component="li"
              key={item.id}
              sx={{
                display: "flex",
                alignItems: "center",
                gap: 1,
                px: 1.5,
                py: 0.5,
                borderTop: i == 0 ? 0 : 1,
                borderColor: "divider",
                "&:hover": { backgroundColor: (theme) => hoverSurface(theme) },
              }}
            >
              <FileIcon
                variant="small"
                file={asFile(item, list == "folders" ? FileType.folder : FileType.file)}
                sx={{ p: 0, display: "flex" }}
                iconProps={{ fontSize: "small" }}
              />
              <Box sx={{ minWidth: 0, flexGrow: 1 }}>
                <Typography variant="body2" sx={{ overflowWrap: "anywhere" }}>
                  {item.name}
                </Typography>
                <Typography variant="caption" color="text.secondary" component="div" noWrap>
                  {[
                    list == "folders" && t("space.files", { count: item.count ?? 0 }),
                    list == "versions" && t("space.count", { count: item.count ?? 0 }),
                    folderOf(item).elements().join(" / "),
                  ]
                    .filter(Boolean)
                    .join(" · ")}
                </Typography>
              </Box>
              <Typography variant="body2" noWrap sx={{ fontVariantNumeric: "tabular-nums", flexShrink: 0 }}>
                {sizeToString(item.size)}
              </Typography>
              <Tooltip title={t(list == "folders" ? "space.openFolder" : "space.open")}>
                <IconButton
                  size="small"
                  aria-label={t(list == "folders" ? "space.openFolderNamed" : "space.openNamed", { name: item.name })}
                  onClick={() => open(list == "folders" ? item.path : folderOf(item).toString())}
                >
                  <FolderArrowRightOutlined fontSize="small" />
                </IconButton>
              </Tooltip>
            </Box>
          ))}
          {data && data[list].length == 0 && (
            <Typography component="li" variant="body2" color="text.secondary" sx={{ px: 1.5, py: 1 }}>
              {t("space.nothing")}
            </Typography>
          )}
        </Box>
      </Box>
      {data?.duplicates && <DuplicateList />}
    </Stack>
  );
};

export default SpaceSetting;
