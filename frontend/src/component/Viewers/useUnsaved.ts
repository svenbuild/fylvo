import i18next from "i18next";
import { closeSnackbar, enqueueSnackbar, SnackbarKey } from "notistack";
import { useCallback, useEffect, useRef } from "react";
import { Metadata } from "../../api/explorer.ts";
import { GeneralViewerState } from "../../redux/globalStateSlice.ts";
import { useAppDispatch } from "../../redux/hooks.ts";
import { selectOption } from "../../redux/thunks/dialog.ts";
import SessionManager, { SessionEndingEvent } from "../../session";
import { Draft, draftKey, removeDraft, takeDraft, writeDraft } from "../../session/drafts.ts";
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
  const usable =
    editable &&
    !!SessionManager.accountId() &&
    !!version &&
    (!!file?.metadata?.[Metadata.share_redirect] || version == file?.primary_entity);

  // An editor may call back with what it was given when it started.
  const now = useRef({ file, version, usable });
  now.current = { file, version, usable };

  // The version the text of a draft was written on, when it is not the one that was opened. A save names
  // it, so a newer version is never replaced unasked.
  const base = useRef<string>();
  // Counts what was opened here, so a save that ends late changes nothing for the next one.
  const opened = useRef(0);
  // The place of this editor's draft, what it wrote there last, and what it has to write.
  const own = useRef<{ key: string; file: string }>();
  const written = useRef<() => void>();
  const pending = useRef<() => void>();
  const timer = useRef<ReturnType<typeof setTimeout>>();
  const notice = useRef<SnackbarKey>();

  const flush = useCallback(() => {
    clearTimeout(timer.current);
    pending.current?.();
    written.current = pending.current ?? written.current;
    pending.current = undefined;
  }, []);

  useEffect(() => {
    // An editor in another tab has taken the draft over: this one keeps what it has.
    const onStorage = (e: StorageEvent) => {
      if (e.key !== null && e.key == own.current?.key && e.newValue === null) {
        (pending.current ?? written.current)?.();
      }
    };
    window.addEventListener("pagehide", flush);
    window.addEventListener(SessionEndingEvent, flush);
    window.addEventListener("storage", onStorage);
    document.addEventListener("visibilitychange", flush);
    return () => {
      flush();
      window.removeEventListener("pagehide", flush);
      window.removeEventListener(SessionEndingEvent, flush);
      window.removeEventListener("storage", onStorage);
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
      opened.current++;
      own.current = undefined;
      written.current = undefined;
      closeNotice();
    }
  }, [viewer?.open, flush]);

  const forget = () => {
    if (own.current) {
      removeDraft(own.current.key);
      own.current = undefined;
    }
  };

  // The text was saved or discarded.
  const done = (of = opened.current) => {
    if (of != opened.current) {
      return;
    }
    clearTimeout(timer.current);
    pending.current = undefined;
    written.current = undefined;
    base.current = undefined;
    closeNotice();
    forget();
  };

  return {
    // The draft of a file just opened with this content.
    open: (content: string): string | undefined => {
      base.current = undefined;
      if (!usable || !file) {
        return undefined;
      }
      const key = draftKey(file);
      let draft: Draft | undefined;
      while ((draft = takeDraft(file, key)) && draft.text == content) {
        removeDraft(key);
      }
      if (!draft) {
        return undefined;
      }
      const taken = draft;
      own.current = { key, file: file.id };
      written.current = () => writeDraft(key, taken);
      const changed = draft.version != version;
      base.current = changed ? draft.version : undefined;
      notice.current = enqueueSnackbar({
        message: i18next.t(`application:modals.${changed ? "draftOlder" : "draftRestored"}`),
        variant: changed ? "warning" : "info",
        autoHideDuration: 20000,
        action: RunAction(i18next.t("application:modals.discardChanges"), () => {
          done();
          reload();
        }),
      });
      return draft.text;
    },
    change: (text: string) => {
      const { file, version, usable } = now.current;
      if (!usable || !file || !version) {
        return;
      }
      // Saved under another name meanwhile.
      if (own.current?.file != file.id) {
        forget();
        own.current = { key: draftKey(file), file: file.id };
      }
      const { key } = own.current;
      const draft = { text, version: base.current ?? version, at: Date.now() };
      pending.current = () => writeDraft(key, draft);
      clearTimeout(timer.current);
      timer.current = setTimeout(flush, draftDelay);
    },
    done,
    opened: () => opened.current,
    // A save went through: what is typed from now on is written on the version it made.
    saved: (of: number) => {
      if (of == opened.current) {
        base.current = undefined;
      }
    },
    // The version a save has to name.
    version: () => base.current ?? now.current.version,
  };
}
