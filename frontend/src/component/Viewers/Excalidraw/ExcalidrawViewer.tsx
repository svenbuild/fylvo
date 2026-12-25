import { LoadingButton } from "@mui/lab";
import { Box, Button, ButtonGroup, Fade, ListItemText, Menu, useTheme } from "@mui/material";
import { TransitionProps } from "@mui/material/transitions";
import React, { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import i18next from "../../../i18n.ts";
import { closeExcalidrawViewer } from "../../../redux/globalStateSlice.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { getEntityContent } from "../../../redux/thunks/file.ts";
import { saveExcalidraw } from "../../../redux/thunks/viewer.ts";
import { SquareMenuItem } from "../../FileManager/ContextMenu/ContextMenu.tsx";
import useActionDisplayOpt, { canUpdate } from "../../FileManager/ContextMenu/useActionDisplayOpt.ts";
import CaretDown from "../../Icons/CaretDown.tsx";
import { useUnsavedClose } from "../useUnsaved.ts";
import ViewerDialog, { ViewerLoading } from "../ViewerDialog.tsx";

const Excalidraw = lazy(() => import("./Excalidraw.tsx"));

const Transition = React.forwardRef(function Transition(
  props: TransitionProps & {
    children: React.ReactElement<any, any>;
  },
  ref: React.Ref<unknown>,
) {
  return <Fade ref={ref} {...props} />;
});

// Fylvo: what is drawn, without the view (selection, zoom, scroll position).
const drawing = (content: string) => {
  try {
    const { elements, files } = JSON.parse(content);
    return JSON.stringify([elements, files]);
  } catch (e) {
    return content;
  }
};

const ExcalidrawViewer = () => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();
  const theme = useTheme();
  const viewerState = useAppSelector((state) => state.globalState.excalidrawViewer);

  const displayOpt = useActionDisplayOpt(viewerState?.file ? [viewerState?.file] : []);
  const supportUpdate = canUpdate(displayOpt);
  const [loading, setLoading] = useState(false);
  const [value, setValue] = useState("");
  const [changedValue, setChangedValue] = useState("");
  const [loaded, setLoaded] = useState(false);
  const [saved, setSaved] = useState(true);
  // Fylvo: the content last reported, so a save only marks as saved what it sent (Excalidraw
  // reports every change of its state, also selection and zoom).
  const lastChange = useRef<string | undefined>(undefined);
  // The state that is stored: as first reported after loading, or as saved.
  const stored = useRef<string | undefined>(undefined);
  // Fylvo: counts openings and closings, so a late answer changes nothing in the next drawing.
  const opened = useRef(0);
  const [anchorEl, setAnchorEl] = useState<null | HTMLElement>(null);
  const saveFunction = useRef(() => {});

  const loadContent = useCallback(() => {
    if (!viewerState || !viewerState.open) {
      return;
    }

    setLoaded(false);
    const of = opened.current;
    dispatch(getEntityContent(viewerState.file, viewerState.version))
      .then((res) => {
        if (of != opened.current) {
          return;
        }
        const content = new TextDecoder().decode(res);
        setValue(content);
        setChangedValue(content);
        setLoaded(true);
      })
      .catch(() => {
        if (of == opened.current) {
          onClose();
        }
      });
  }, [viewerState]);

  useEffect(() => {
    opened.current++;
    if (!viewerState || !viewerState.open) {
      return;
    }

    setSaved(true);
    stored.current = undefined;
    loadContent();
  }, [viewerState?.open]);

  const onClose = useCallback(() => {
    dispatch(closeExcalidrawViewer());
  }, [dispatch]);

  const openMore = useCallback(
    (e: React.MouseEvent<any>) => {
      setAnchorEl(e.currentTarget);
    },
    [dispatch],
  );

  const onSave = useCallback(
    async (saveAs?: boolean): Promise<boolean> => {
      if (!viewerState?.file) {
        return false;
      }

      setAnchorEl(null);
      setLoading(true);
      const sent = changedValue;
      try {
        const saved = await dispatch(saveExcalidraw(changedValue, viewerState.file, viewerState.version, saveAs));
        if (saved) {
          stored.current = sent;
        }
        // Only a save that went through, and not edits made meanwhile; a refused one keeps
        // the changes marked.
        if (saved && (lastChange.current === undefined || lastChange.current == sent)) {
          setSaved(true);
        }
        return !!saved && !unsaved();
      } catch (e) {
        return false;
      } finally {
        setLoading(false);
      }
    },
    [changedValue, viewerState],
  );

  const onChange = useCallback((v: string) => {
    lastChange.current = v;
    stored.current ??= v;
    setChangedValue(v);
    setSaved(false);
  }, []);

  const unsaved = () =>
    supportUpdate &&
    stored.current !== undefined &&
    lastChange.current !== undefined &&
    drawing(stored.current) != drawing(lastChange.current);

  const handleDialogClose = useUnsavedClose(!!viewerState?.open, unsaved, onSave, () => undefined, onClose);

  const onSaveShortcut = useCallback(() => {
    if (!saved && supportUpdate) {
      onSave(false);
    }
  }, [saved, supportUpdate, onSave]);

  useEffect(() => {
    saveFunction.current = () => {
      if (!saved && supportUpdate) {
        onSave(false);
      }
    };
  }, [saved, supportUpdate, onSave]);

  return (
    <ViewerDialog
      file={viewerState?.file}
      loading={loading}
      readOnly={!supportUpdate}
      actions={
        <Box sx={{ display: "flex", gap: 1 }}>
          {supportUpdate && (
            <ButtonGroup disabled={loading || !loaded || saved} disableElevation variant="contained">
              <LoadingButton loading={loading} variant={"contained"} onClick={() => onSave(false)}>
                <span>{t("fileManager.save")}</span>
              </LoadingButton>
              <Button size="small" onClick={openMore}>
                <CaretDown sx={{ fontSize: "12px!important" }} />
              </Button>
            </ButtonGroup>
          )}
        </Box>
      }
      fullScreenToggle
      dialogProps={{
        open: !!(viewerState && viewerState.open),
        onClose: handleDialogClose,
        fullWidth: true,
        maxWidth: "lg",
        TransitionComponent: Transition,
      }}
    >
      <Menu
        anchorEl={anchorEl}
        open={Boolean(anchorEl)}
        onClose={() => setAnchorEl(null)}
        slotProps={{
          paper: {
            sx: {
              minWidth: 150,
            },
          },
        }}
      >
        <SquareMenuItem onClick={() => onSave(true)} dense>
          <ListItemText>{t("modals.saveAs")}</ListItemText>
        </SquareMenuItem>
      </Menu>
      {!loaded && <ViewerLoading />}
      {loaded && (
        <Suspense fallback={<ViewerLoading />}>
          <Excalidraw
            language={i18next.language}
            value={changedValue}
            initialValue={value}
            readOnly={!supportUpdate}
            darkMode={theme.palette.mode === "dark"}
            onChange={(v) => onChange(v as string)}
            onSaveShortcut={onSaveShortcut}
          />
        </Suspense>
      )}
    </ViewerDialog>
  );
};

export default ExcalidrawViewer;
