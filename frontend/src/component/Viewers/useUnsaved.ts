import i18next from "i18next";
import { closeSnackbar, enqueueSnackbar, SnackbarKey } from "notistack";
import { useCallback, useEffect, useRef } from "react";
import { FileResponse, Metadata } from "../../api/explorer.ts";
import { GeneralViewerState } from "../../redux/globalStateSlice.ts";
import { useAppDispatch } from "../../redux/hooks.ts";
import { selectOption } from "../../redux/thunks/dialog.ts";
import SessionManager from "../../session";
import { Draft, readDraft, removeDraft, writeDraft } from "../../session/drafts.ts";
import { RunAction } from "../Common/Snackbar/snackbar.tsx";

// Fylvo: closing an editor with unsaved changes asks whether to save them, leaving the page is warned about
// by the browser. unsaved is asked when it matters; save answers whether everything is saved.
export function useUnsavedClose(
  open: boolean,
  unsaved: () => boolean,
  save: () => Promise<boolean>,
  discard: () => void,
  close: () => void,
) {
  const dispatch = useAppDispatch();
  const unsavedRef = useRef(unsaved);
  unsavedRef.current = unsaved;
  const asking = useRef(false);

  useEffect(() => {
    if (!open) {
      return;
    }
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      if (unsavedRef.current()) {
        e.preventDefault();
      }
    };
    window.addEventListener("beforeunload", onBeforeUnload);
    return () => window.removeEventListener("beforeunload", onBeforeUnload);
  }, [open]);

  return useCallback(async () => {
    if (asking.current) {
      return;
    }
    if (!unsavedRef.current()) {
      close();
      return;
    }
    asking.current = true;
    try {
      const choice = await dispatch(
        selectOption(
          [
            { name: i18next.t("application:fileManager.save"), value: "save" },
            { name: i18next.t("application:modals.discardChanges"), value: "discard" },
          ],
          "application:modals.saveChangesQuestion",
        ),
      );
      if (choice == "discard") {
        discard();
        close();
      } else if (await save()) {
        close();
      }
    } catch (e) {
      // Cancelled, or not saved: the editor stays.
    } finally {
      asking.current = false;
    }
  }, [dispatch, save, discard, close]);
}

const draftDelay = 500;

// Fylvo: keeps what is typed as a draft until it is saved or discarded, and brings it back when the file is
// opened again. Not for guests, read-only files and older versions.
export function useDraft(viewer: GeneralViewerState | undefined, editable: boolean, reload: () => void) {
  const file = viewer?.file;
  const version = viewer?.version;
  const uid = SessionManager.currentLoginOrNull()?.user.id;
  const usable =
    editable && !!uid && !!version && (!!file?.metadata?.[Metadata.share_redirect] || version == file?.primary_entity);

  // An editor may call back with what it was given when it started.
  const now = useRef({ file, version, uid, usable });
  now.current = { file, version, uid, usable };

  // The version the text of a draft was written on, when it is not the one that was opened. A save names
  // it, so a newer version is never replaced unasked.
  const base = useRef<string>();
  const pending = useRef<() => void>();
  const timer = useRef<ReturnType<typeof setTimeout>>();
  const notice = useRef<SnackbarKey>();

  const flush = useCallback(() => {
    clearTimeout(timer.current);
    pending.current?.();
    pending.current = undefined;
  }, []);

  useEffect(() => {
    window.addEventListener("pagehide", flush);
    document.addEventListener("visibilitychange", flush);
    return () => {
      window.removeEventListener("pagehide", flush);
      document.removeEventListener("visibilitychange", flush);
    };
  }, [flush]);

  const closeNotice = () => {
    if (notice.current !== undefined) {
      closeSnackbar(notice.current);
      notice.current = undefined;
    }
  };

  // Editor closed (also by another page): the last words are kept, the notice goes.
  useEffect(() => {
    if (!viewer?.open) {
      flush();
      closeNotice();
    }
  }, [viewer?.open, flush]);

  // The text was saved or discarded.
  const done = (of: FileResponse | undefined = now.current.file) => {
    clearTimeout(timer.current);
    pending.current = undefined;
    base.current = undefined;
    closeNotice();
    if (uid && of) {
      removeDraft(of);
    }
  };

  return {
    // The draft of a file just opened with this content.
    open: (content: string): string | undefined => {
      base.current = undefined;
      const draft: Draft | undefined = usable && file ? readDraft(file) : undefined;
      if (!draft || !file) {
        return undefined;
      }
      if (draft.text == content) {
        removeDraft(file);
        return undefined;
      }
      const changed = draft.version != version;
      base.current = changed ? draft.version : undefined;
      notice.current = enqueueSnackbar({
        message: i18next.t(`application:modals.${changed ? "draftOlder" : "draftRestored"}`),
        variant: changed ? "warning" : "info",
        autoHideDuration: 20000,
        action: RunAction(i18next.t("application:modals.discardChanges"), () => {
          done(file);
          reload();
        }),
      });
      return draft.text;
    },
    change: (text: string) => {
      const { file, version, uid, usable } = now.current;
      if (!usable || !file || !version) {
        return;
      }
      pending.current = () => writeDraft(file, { text, version: base.current ?? version }, uid);
      clearTimeout(timer.current);
      timer.current = setTimeout(flush, draftDelay);
    },
    done,
    // A save went through: what is typed from now on is written on the version it made.
    saved: () => (base.current = undefined),
    // The version a save has to name.
    version: () => base.current ?? now.current.version,
  };
}
