import { FileResponse } from "../api/explorer.ts";
import SessionManager from "./index.ts";

// Fylvo: unsaved text of the editors, kept in this browser per account, file and editor, with the version of
// the file it was written on. An editor removes only its own. Gone with the sign-out.

export interface Draft {
  text: string;
  version: string;
  at: number;
}

const prefix = "fylvo_draft_";
// More than this stays in the editor only (the browser keeps about 5 MB for a site).
const maxLength = 1000000;

const fileKey = (file: FileResponse) => `${prefix}${SessionManager.accountId()}_${file.id}_`;

// Where one editor keeps its draft of the file.
export const draftKey = (file: FileResponse) => `${fileKey(file)}${Date.now()}${Math.random().toString(36).slice(2)}`;

// Also in another tab.
const signedOut = () => SessionManager.isSignedOut(SessionManager.accountId());

export const removeDraft = (key: string) => {
  try {
    localStorage.removeItem(key);
  } catch (e) {}
};

// Hands the latest draft of the file over to the editor with this key. When it is of an editor that is still
// open in another tab, that one notices and keeps its own again (see useDraft).
export const takeDraft = (file: FileResponse, key: string): Draft | undefined => {
  if (signedOut()) {
    return undefined;
  }
  try {
    const [latest] = Object.keys(localStorage)
      .filter((k) => k.startsWith(fileKey(file)))
      .map((k) => ({ key: k, draft: JSON.parse(localStorage.getItem(k) ?? "{}") as Draft }))
      .sort((a, b) => b.draft.at - a.draft.at);
    if (!latest) {
      return undefined;
    }
    localStorage.removeItem(latest.key);
    writeDraft(key, latest.draft);
    return latest.draft;
  } catch (e) {
    return undefined;
  }
};

export const writeDraft = (key: string, draft: Draft) => {
  if (signedOut()) {
    return;
  }
  try {
    if (draft.text.length <= maxLength) {
      localStorage.setItem(key, JSON.stringify(draft));
      return;
    }
  } catch (e) {
    // No room left.
  }
  // An older state is no use.
  removeDraft(key);
};

export const clearDrafts = (uid: string) => {
  try {
    Object.keys(localStorage)
      .filter((key) => key.startsWith(`${prefix}${uid}_`))
      .forEach((key) => localStorage.removeItem(key));
  } catch (e) {}
};
