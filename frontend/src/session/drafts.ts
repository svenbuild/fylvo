import { FileResponse } from "../api/explorer.ts";
import SessionManager from "./index.ts";

// Fylvo: unsaved text of the editors, kept in this browser per account and file, with the version of the
// file it was written on. Gone with the sign-out.

export interface Draft {
  text: string;
  version: string;
}

const prefix = "fylvo_draft_";
// More than this stays in the editor only (the browser keeps about 5 MB for a site).
const maxLength = 1000000;

const currentUid = () => SessionManager.currentLoginOrNull()?.user.id;

const draftKey = (file: FileResponse) => `${prefix}${currentUid()}_${file.id}`;

export const readDraft = (file: FileResponse): Draft | undefined => {
  try {
    const raw = localStorage.getItem(draftKey(file));
    return raw ? (JSON.parse(raw) as Draft) : undefined;
  } catch (e) {
    return undefined;
  }
};

export const removeDraft = (file: FileResponse) => {
  try {
    localStorage.removeItem(draftKey(file));
  } catch (e) {}
};

export const writeDraft = (file: FileResponse, draft: Draft, uid?: string) => {
  // Signed out (also in another tab) or another account meanwhile.
  if (!uid || uid != currentUid() || SessionManager.isSignedOut(uid)) {
    return;
  }
  try {
    if (draft.text.length <= maxLength) {
      localStorage.setItem(draftKey(file), JSON.stringify(draft));
      return;
    }
  } catch (e) {
    // No room left.
  }
  // An older state is no use.
  removeDraft(file);
};

export const clearDrafts = (uid: string) => {
  try {
    Object.keys(localStorage)
      .filter((key) => key.startsWith(`${prefix}${uid}_`))
      .forEach((key) => localStorage.removeItem(key));
  } catch (e) {}
};
