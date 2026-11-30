import { Box, Stack, useMediaQuery, useTheme } from "@mui/material";
import { inlineRenameAway } from "./Explorer/useInlineRename.ts";
import React, { useCallback, useEffect, useRef } from "react";
import useNavigation from "../../hooks/useNavigation.tsx";
import { clearSelected } from "../../redux/fileManagerSlice.ts";
import { resetDialogs } from "../../redux/globalStateSlice.ts";
import { useAppDispatch, useAppSelector } from "../../redux/hooks.ts";
import { isMacbook } from "../../redux/thunks/file.ts";
import { resetFm, selectAll } from "../../redux/thunks/filemanager.ts";
import { revalidateFolder } from "../../redux/thunks/revalidate.ts";
import {
  cancelCut,
  clipSelection,
  deleteSelected,
  goUp,
  openSelected,
  pasteClipboard,
  pasteFiles,
  renameSelected,
  undoLast,
} from "../../redux/thunks/shortcuts.ts";
import { uploadListClass } from "../Uploader/Popup/uploadListClass.ts";
import Explorer from "./Explorer/Explorer.tsx";
import { FmIndexContext } from "./FmIndexContext.tsx";
import PaginationFooter from "./Pagination/PaginationFooter.tsx";
import { ReadMe } from "./ReadMe/ReadMe.tsx";
import Sidebar from "./Sidebar/Sidebar.tsx";
import SidebarDialog from "./Sidebar/SidebarDialog.tsx";
import NavHeader from "./TopBar/NavHeader.tsx";

export const FileManagerIndex = {
  main: 0,
  selector: 1,
};

// Fylvo: what keeps the keys from the file view. The upload list does not keep a paste from it.
const openModals = ".MuiModal-root:not(.MuiModal-hidden)";
const openViewer = ".PhotoView-Portal";

export interface FileManagerProps {
  index?: number;
  initialPath?: string;
  skipRender?: boolean;
}

export const FileManager = ({ index = 0, initialPath, skipRender }: FileManagerProps) => {
  const dispatch = useAppDispatch();
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("sm"));
  const isTablet = useMediaQuery(theme.breakpoints.down("md"));

  useNavigation(index, initialPath);

  useEffect(() => {
    if (index == FileManagerIndex.main) {
      dispatch(resetDialogs());
      return () => {
        dispatch(resetFm(index));
      };
    }
  }, []);

  // Fylvo: back in this tab, or online again: the folder may have changed meanwhile.
  useEffect(() => {
    if (index != FileManagerIndex.main) {
      return;
    }
    const revalidate = () => {
      if (document.visibilityState == "visible") {
        dispatch(revalidateFolder(index));
      }
    };
    document.addEventListener("visibilitychange", revalidate);
    window.addEventListener("online", revalidate);
    return () => {
      document.removeEventListener("visibilitychange", revalidate);
      window.removeEventListener("online", revalidate);
    };
  }, [dispatch, index]);

  // Fylvo: when a folder opens, the focused file card goes away and the focus with it. The file
  // view takes it back, so the keys keep working (not when the focus is somewhere else).
  const viewRef = useRef<HTMLDivElement>(null);
  const list = useAppSelector((state) => state.fileManager[index].list);
  useEffect(() => {
    if (index == FileManagerIndex.main && (!document.activeElement || document.activeElement == document.body)) {
      viewRef.current?.focus({ preventScroll: true });
    }
  }, [list]);

  // Fylvo: the keys of a file manager, while the file view (view) has the focus, or nothing has
  // it (see below). Keys typed into a field are left alone.
  const pasteTimer = useRef<ReturnType<typeof setTimeout>>();
  const handleKey = useCallback(
    (e: KeyboardEvent, view: HTMLElement) => {
      const target = e.target as HTMLElement;
      if (
        index != FileManagerIndex.main ||
        e.isComposing ||
        target.isContentEditable ||
        target.closest("input, textarea, select") ||
        dispatch(inlineRenameAway(index, e.key == "Escape"))
      ) {
        return;
      }
      const mod = isMacbook ? e.metaKey : e.ctrlKey;
      const otherMod = isMacbook ? e.ctrlKey : e.metaKey;
      const textSelected = !!window.getSelection()?.toString();
      const key = e.key.length == 1 ? e.key.toLowerCase() : e.key;
      let action: (() => unknown) | undefined;
      if (mod && !otherMod && !e.altKey && !e.shiftKey) {
        switch (key) {
          case "a":
            action = () => dispatch(selectAll(index));
            break;
          case "c":
          case "x":
            // Marked text on the page is copied as text.
            if (!textSelected) {
              action = () => dispatch(clipSelection(index, key == "x"));
            }
            break;
          case "v":
            // Fylvo: the paste event that follows tells what is in the clipboard (onPaste). A browser
            // that sends none here pastes the remembered files.
            clearTimeout(pasteTimer.current);
            pasteTimer.current = setTimeout(() => {
              pasteTimer.current = undefined;
              dispatch(pasteClipboard(index));
            }, 200);
            break;
          case "z":
            action = () => dispatch(undoLast(index));
            break;
          case "Backspace":
            if (isMacbook) {
              action = () => dispatch(deleteSelected(index));
            }
            break;
        }
      } else if (
        e.shiftKey &&
        !e.altKey &&
        !otherMod &&
        (isMacbook ? mod && key == "Backspace" : !mod && key == "Delete")
      ) {
        action = () => dispatch(deleteSelected(index, true));
      } else if (!e.ctrlKey && !e.metaKey && !e.shiftKey) {
        switch (key) {
          case "Delete":
            action = !e.altKey ? () => dispatch(deleteSelected(index)) : undefined;
            break;
          case "F2":
            // A row in the list or grid renames itself when it has the focus (useInlineRename);
            // otherwise the rename dialog opens.
            action = !e.altKey ? () => dispatch(renameSelected(index, view.contains(target))) : undefined;
            break;
          case "Enter":
            // A focused button (breadcrumb, toolbar) keeps its own Enter; a file card does not.
            if (!e.altKey && (!target.closest("button, a, [role='button']") || target.closest("[data-rect-id]"))) {
              action = () => dispatch(openSelected(index));
            }
            break;
          case "Backspace":
            action = !e.altKey ? () => dispatch(goUp(index)) : undefined;
            break;
          case "ArrowUp":
            action = e.altKey ? () => dispatch(goUp(index)) : undefined;
            break;
          case "Escape":
            action = !e.altKey
              ? () => {
                  dispatch(clearSelected({ index, value: {} }));
                  dispatch(cancelCut());
                }
              : undefined;
            break;
        }
      }
      if (action) {
        e.preventDefault();
        // After the action (for example a question that closed and took the focus with the
        // deleted card), the file view takes the focus back if nothing else has it.
        Promise.resolve(action()).finally(() =>
          setTimeout(() => {
            if (!document.activeElement || document.activeElement == document.body) {
              view.focus({ preventScroll: true });
            }
          }, 300),
        );
      }
    },
    [dispatch, index],
  );

  // Fylvo: Ctrl+V in the file view, on the page itself or in the upload list, but not in a field or
  // while a dialog, menu or viewer is open.
  useEffect(() => {
    if (index != FileManagerIndex.main) {
      return;
    }
    const onPaste = (e: ClipboardEvent) => {
      const target = e.target as HTMLElement;
      const here =
        !!viewRef.current?.contains(target) || target == document.body || !!target.closest?.(`.${uploadListClass}`);
      if (
        !here ||
        target.isContentEditable ||
        target.closest?.("input, textarea, select") ||
        document.querySelector(`${openModals}:not(.${uploadListClass}), ${openViewer}`)
      ) {
        return;
      }
      const asked = pasteTimer.current !== undefined;
      clearTimeout(pasteTimer.current);
      pasteTimer.current = undefined;
      if (e.clipboardData?.files.length) {
        e.preventDefault();
        dispatch(pasteFiles(index, e.clipboardData));
      } else if (asked) {
        dispatch(pasteClipboard(index));
      }
    };
    document.addEventListener("paste", onPaste);
    return () => document.removeEventListener("paste", onPaste);
  }, [dispatch, index]);

  // Keys in a menu or dialog opened from here (they are portals) are left alone.
  const onKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLElement>) => {
      if (e.currentTarget.contains(e.target as Node)) {
        handleKey(e.nativeEvent, e.currentTarget);
      }
    },
    [handleKey],
  );

  // Fylvo: after a dialog closes, the focus often rests on the page itself. The keys work there
  // too, as long as no modal dialog, menu, popup or image viewer is open (the upload list is none).
  useEffect(() => {
    if (index != FileManagerIndex.main) {
      return;
    }
    const onPageKey = (e: KeyboardEvent) => {
      if (e.target == document.body && viewRef.current && !document.querySelector(`${openModals}, ${openViewer}`)) {
        handleKey(e, viewRef.current);
      }
    };
    document.addEventListener("keydown", onPageKey);
    return () => document.removeEventListener("keydown", onPageKey);
  }, [handleKey, index]);

  if (skipRender) {
    return null;
  }

  return (
    <FmIndexContext.Provider value={index}>
      <Stack
        onClick={(e) => {
          e.currentTarget.focus();
        }}
        ref={viewRef}
        onKeyDown={onKeyDown}
        data-fm-index={index}
        direction={"column"}
        sx={{
          flexGrow: 1,
          minWidth: 0,
          minHeight: 0,
          mb: index == FileManagerIndex.main && !isMobile ? 1 : 0,
          overflow: "auto",
          "&:focus": {
            outline: "none",
          },
        }}
        tabIndex={0}
        spacing={0}
      >
        <NavHeader />
        <Box sx={{ display: "flex", flexGrow: 1, minHeight: 0, pt: { xs: 0, sm: 1 }, overflowY: "auto" }}>
          <Explorer />
          {index == FileManagerIndex.main && (isTablet ? <SidebarDialog /> : <Sidebar />)}
          {index == FileManagerIndex.main && <ReadMe />}
        </Box>
        <PaginationFooter />
      </Stack>
    </FmIndexContext.Provider>
  );
};
