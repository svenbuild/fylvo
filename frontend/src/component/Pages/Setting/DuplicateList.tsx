import { Box, Button, IconButton, LinearProgress, Tooltip, Typography } from "@mui/material";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { DuplicateGroup, getDuplicates } from "../../../api/space.ts";
import { useAppDispatch } from "../../../redux/hooks.ts";
import { navigateToPath } from "../../../redux/thunks/filemanager.ts";
import { sizeToString } from "../../../util";
import CrUri from "../../../util/uri.ts";
import { FileManagerIndex } from "../../FileManager/FileManager.tsx";
import FolderArrowRightOutlined from "../../Icons/FolderArrowRightOutlined.tsx";

// Fylvo: own files with the same content. They are only shown.
const DuplicateList = () => {
  const { t } = useTranslation("application");
  const dispatch = useAppDispatch();
  const [groups, setGroups] = useState<DuplicateGroup[] | undefined>();
  const [loading, setLoading] = useState(false);
  const left = useRef(false);

  useEffect(() => {
    left.current = false;
    return () => {
      left.current = true;
    };
  }, []);

  const load = async () => {
    setLoading(true);
    try {
      const res = await dispatch(getDuplicates());
      if (!left.current) {
        setGroups(res.groups);
      }
    } catch (e) {
      // Shown by the request.
    }
    if (!left.current) {
      setLoading(false);
    }
  };

  return (
    <Box aria-busy={loading}>
      <Typography variant="h6">{t("space.duplicates")}</Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        {t("space.duplicatesDes")}
      </Typography>
      <Button variant="outlined" disabled={loading} onClick={load}>
        {t("space.duplicatesShow")}
      </Button>
      <Box sx={{ height: 4, mt: 0.5 }}>{loading && <LinearProgress sx={{ height: 2 }} />}</Box>
      {groups?.map((group) => (
        <Box
          component="ul"
          key={group.files[0].id}
          sx={{ listStyle: "none", p: 0, m: 0, mb: 1, border: 1, borderColor: "divider", borderRadius: 1 }}
        >
          {group.files.map((file) => {
            const folder = new CrUri(file.path).parent();
            return (
              <Box component="li" key={file.id} sx={{ display: "flex", alignItems: "center", gap: 1, px: 1.5, py: 0.5 }}>
                <Box sx={{ minWidth: 0, flexGrow: 1 }}>
                  <Typography variant="body2" sx={{ overflowWrap: "anywhere" }}>
                    {file.name}
                  </Typography>
                  <Typography variant="caption" color="text.secondary" component="div" sx={{ overflowWrap: "anywhere" }}>
                    {folder.elements().join(" / ")}
                  </Typography>
                </Box>
                <Typography variant="body2" noWrap sx={{ fontVariantNumeric: "tabular-nums", flexShrink: 0 }}>
                  {sizeToString(file.size)}
                </Typography>
                <Tooltip title={t("space.open")}>
                  <IconButton
                    size="small"
                    aria-label={t("space.openNamed", { name: [...folder.elements(), file.name].join(" / ") })}
                    onClick={() => dispatch(navigateToPath(FileManagerIndex.main, folder.toString()))}
                  >
                    <FolderArrowRightOutlined fontSize="small" />
                  </IconButton>
                </Tooltip>
              </Box>
            );
          })}
          {group.more && (
            <Typography component="li" variant="caption" color="text.secondary" sx={{ px: 1.5 }}>
              {t("space.duplicatesMore")}
            </Typography>
          )}
        </Box>
      ))}
      <Typography role="status" variant="body2" color="text.secondary">
        {groups?.length == 0 && t("space.nothing")}
      </Typography>
    </Box>
  );
};

export default DuplicateList;
