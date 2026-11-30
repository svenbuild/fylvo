import { enqueueSnackbar } from "notistack";
import React, { useCallback, useContext, useEffect, useRef, useState } from "react";
import { useHotkeys } from "react-hotkeys-hook";
import { FileType } from "../../../api/explorer.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { AppThunk } from "../../../redux/store.ts";
import { fileDoubleClicked, inlineRenameSubmit } from "../../../redux/thunks/file.ts";
import { DefaultCloseAction } from "../../Common/Snackbar/snackbar.tsx";
import { getActionOpt } from "../ContextMenu/useActionDisplayOpt.ts";
import { FmIndexContext } from "../FmIndexContext.tsx";
import { FmFile } from "./GridView/GridView.tsx";

export interface UseInlineRenameOptions {
  file: FmFile;
  isSelected?: boolean;
  uploading?: boolean;
  isTouch: boolean;
}

// Fylvo: how many cards or rows of each file are drawn now, by file manager (see renameSelected).
const drawn = new Map<string, number>();
export const inlineRenameDrawn = (fmIndex: number, path: string) => !!drawn.get(`${fmIndex}|${path}`);

// Fylvo: a rename being typed into a card that is no longer drawn (scrolled out of the grid or
// list); the card takes it up again when it is drawn again.
let draft: { key: string; value: string } | undefined;

// True while a name is being typed into a card.
export const inlineRenaming = (fmIndex: number) => !!draft?.key.startsWith(`${fmIndex}|`);

// True while such a rename waits for its card: the keys of the file manager are left alone then,
// as they were while the field had the focus. Dropped when the selection moved on.
export function inlineRenameAway(fmIndex: number, cancel = false): AppThunk<boolean> {
  return (_dispatch, getState) => {
    if (!draft || !draft.key.startsWith(`${fmIndex}|`) || drawn.get(draft.key)) {
      return false;
    }
    const selected = Object.keys(getState().fileManager[fmIndex].selected);
    if (!cancel && selected.length == 1 && `${fmIndex}|${selected[0]}` == draft.key) {
      return true;
    }
    draft = undefined;
    return false;
  };
}

export function useInlineRename({ file, isSelected, uploading, isTouch }: UseInlineRenameOptions) {
  const dispatch = useAppDispatch();
  const fmIndex = useContext(FmIndexContext);
  const key = `${fmIndex}|${file.path}`;

  useEffect(() => {
    drawn.set(key, (drawn.get(key) ?? 0) + 1);
    return () => {
      const count = (drawn.get(key) ?? 1) - 1;
      if (count > 0) {
        drawn.set(key, count);
      } else {
        drawn.delete(key);
      }
    };
  }, [key]);

  const isSoleSelected = useAppSelector(
    (state) =>
      !!state.fileManager[fmIndex].selected[file.path] && Object.keys(state.fileManager[fmIndex].selected).length === 1,
  );

  // A draft is taken up only while its file is still the only one selected.
  const resumed = useRef(draft?.key == key && isSoleSelected);
  if (draft?.key == key && !resumed.current) {
    draft = undefined;
  }
  const [isEditing, setIsEditing] = useState(() => resumed.current);
  const [editValue, setEditValue] = useState(() => (resumed.current ? draft?.value ?? "" : ""));

  useEffect(() => {
    if (isEditing) {
      draft = { key, value: editValue };
    } else if (draft?.key == key) {
      draft = undefined;
    }
  }, [isEditing, editValue, key]);
  const renameTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  // Clear rename timer on unmount
  useEffect(() => {
    return () => {
      if (renameTimerRef.current) {
        clearTimeout(renameTimerRef.current);
      }
    };
  }, []);

  // Auto-focus and select text when entering edit mode
  useEffect(() => {
    if (isEditing && inputRef.current) {
      inputRef.current.focus({ preventScroll: resumed.current });
      if (resumed.current) {
        resumed.current = false;
        return;
      }
      const lastDot = file.type == FileType.folder ? 0 : file.name.lastIndexOf(".");
      inputRef.current.setSelectionRange(0, lastDot > 0 ? lastDot : file.name.length);
    }
  }, [isEditing]);

  // Fylvo: after the rename (also when the renamed row is drawn anew) the file view gets the
  // focus back, so keys like Ctrl+Z work right away. Not when the user clicked somewhere else.
  useEffect(() => {
    const fileView = isEditing ? inputRef.current?.closest<HTMLElement>("[data-fm-index]") : undefined;
    if (!fileView) {
      return;
    }
    return () => {
      setTimeout(() => {
        if (!document.activeElement || document.activeElement == document.body) {
          fileView.focus({ preventScroll: true });
        }
      });
    };
  }, [isEditing]);

  // Disable draggable on the ancestor while editing so react-dnd's
  // HTML5Backend doesn't hijack mousedown+mousemove for text selection.
  useEffect(() => {
    if (!isEditing || !inputRef.current) return;
    const draggableAncestor = inputRef.current.closest<HTMLElement>('[draggable="true"]');
    if (!draggableAncestor) return;
    draggableAncestor.setAttribute("draggable", "false");
    return () => {
      draggableAncestor.setAttribute("draggable", "true");
    };
  }, [isEditing]);

  // Exit edit mode and cancel rename timer when deselected
  useEffect(() => {
    if (!isSelected) {
      if (renameTimerRef.current) {
        clearTimeout(renameTimerRef.current);
        renameTimerRef.current = null;
      }
      if (isEditing) {
        setTimeout(() => {
          setIsEditing(false);
        }, 500);
      }
    }
  }, [isSelected, isEditing]);

  const enterEditMode = useCallback(() => {
    const displayOpt = getActionOpt([file]);
    if (!displayOpt.showRename) {
      return;
    }
    setIsEditing(true);
    setEditValue(file.name);
  }, [file]);

  const canRename = isSoleSelected && !uploading && !isEditing;
  // Fylvo: only while this file manager has the focus, not in a dialog or viewer above it.
  useHotkeys(
    "f2",
    (e) => {
      if ((e.target as HTMLElement | null)?.closest?.(`[data-fm-index="${fmIndex}"]`)) {
        e.preventDefault();
        enterEditMode();
      }
    },
    { enabled: canRename },
    [enterEditMode, canRename, fmIndex],
  );

  const onNameClick = useCallback(
    (e: React.MouseEvent<HTMLElement>) => {
      const displayOpt = getActionOpt([file]);
      if (!displayOpt.showRename || !canRename || isTouch || e.ctrlKey || e.metaKey || e.shiftKey) {
        return;
      }
      e.stopPropagation();
      if (renameTimerRef.current) {
        clearTimeout(renameTimerRef.current);
      }
      renameTimerRef.current = setTimeout(enterEditMode, 500);
    },
    [file, canRename, isTouch, enterEditMode],
  );

  const onNameDoubleClick = useCallback(
    (e: React.MouseEvent<HTMLElement>) => {
      if (renameTimerRef.current) {
        clearTimeout(renameTimerRef.current);
        renameTimerRef.current = null;
      }
      e.stopPropagation();
      dispatch(fileDoubleClicked(fmIndex, file, e));
    },
    [dispatch, fmIndex, file],
  );

  const submitRename = useCallback(async () => {
    const newName = editValue;
    if (newName === file.name) {
      setIsEditing(false);
      return;
    }

    const error: string | undefined = await dispatch(inlineRenameSubmit(fmIndex, file, newName));
    if (error) {
      enqueueSnackbar({ message: error, variant: "warning", action: DefaultCloseAction });
      inputRef.current?.focus();
      return;
    }

    setIsEditing(false);
  }, [editValue, file, dispatch, fmIndex]);

  const onInputKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      e.stopPropagation();
      if (e.key === "Enter" && !e.nativeEvent.isComposing) {
        e.preventDefault();
        submitRename();
      } else if (e.key === "Escape") {
        e.preventDefault();
        setIsEditing(false);
      }
    },
    [submitRename],
  );

  const onInputBlur = useCallback(() => {
    submitRename();
  }, [submitRename]);

  const onInputChange = useCallback((e: React.ChangeEvent<HTMLInputElement>) => {
    setEditValue(e.target.value);
  }, []);

  const stopPropagation = useCallback((e: React.SyntheticEvent) => {
    e.stopPropagation();
  }, []);

  return {
    isEditing,
    editValue,
    inputRef,
    onNameClick,
    onNameDoubleClick,
    onInputKeyDown,
    onInputBlur,
    onInputChange,
    stopPropagation,
  };
}
