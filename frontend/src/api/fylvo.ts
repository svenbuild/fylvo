// Fylvo: account preferences, favorites and tags (design/customize-plan.md). The server knows the
// defaults and always answers with the effective values.
import { FileResponse } from "./explorer.ts";
import { defaultOpts, send, ThunkResponse } from "./request.ts";
import { User } from "./user.ts";

export type SidebarItemType =
  | "home"
  | "my_files"
  | "favorites"
  | "tags"
  | "shared_with_me"
  | "trash"
  | "category"
  | "link"
  | "heading"
  | "connected";

export interface SidebarItem {
  type: SidebarItemType;
  category?: string;
  uri?: string;
  name?: string;
  id?: string;
  hidden?: boolean;
}

export type HomeWidgetType = "recent" | "favorites" | "links" | "tags" | "storage";

export interface HomeWidget {
  type: HomeWidgetType;
  hidden?: boolean;
}

export type Density = "compact" | "normal" | "comfortable";
export type AppearanceMode = "system" | "light" | "dark";
export type StartPage = "" | "home" | "my_files";

export interface Prefs {
  sidebar: { items: SidebarItem[] };
  home: { widgets: HomeWidget[] };
  start_page: StartPage;
  view: { density: Density; layout?: string; sort_by?: string; sort_direction?: string };
  appearance: { mode: AppearanceMode; accent: string };
  mobile: Record<string, any>;
  favorites: string[];
  customized: string[];
}

export interface PrefsPatch {
  // null drops the saved part, back to the default.
  // base: the links the editor started from (links pinned elsewhere meanwhile are kept).
  sidebar?: { items: SidebarItem[]; base?: string[] } | null;
  home?: { widgets: HomeWidget[] } | null;
  start_page?: StartPage;
  view?: { density: Density };
  appearance?: { mode?: AppearanceMode; accent?: string };
}

export interface FavoritesResponse {
  files: FileResponse[];
  unavailable: number;
}

export interface TagInfo {
  name: string;
  color: string;
  count: number;
}

// A function, not a constant: request.ts is not initialized yet when this module loads.
const quiet = () => ({ ...defaultOpts, bypassSnackbar: () => true });

export function getPrefs(): ThunkResponse<Prefs> {
  return async (dispatch) => dispatch(send("/fylvo/prefs", { method: "GET" }, quiet()));
}

export function sendPatchPrefs(patch: PrefsPatch): ThunkResponse<Prefs> {
  return async (dispatch) => dispatch(send("/fylvo/prefs", { method: "PATCH", data: patch }, defaultOpts));
}

export function sendResetPrefs(): ThunkResponse<Prefs> {
  return async (dispatch) => dispatch(send("/fylvo/prefs", { method: "DELETE" }, defaultOpts));
}

export function getFavorites(): ThunkResponse<FavoritesResponse> {
  return async (dispatch) => dispatch(send("/fylvo/favorites", { method: "GET" }, defaultOpts));
}

export interface FavoriteIds {
  favorites: string[];
}

export function sendAddFavorites(uris: string[]): ThunkResponse<FavoriteIds> {
  return async (dispatch) => dispatch(send("/fylvo/favorites", { method: "PUT", data: { uris } }, defaultOpts));
}

export function sendRemoveFavorites(ids: string[]): ThunkResponse<FavoriteIds> {
  return async (dispatch) => dispatch(send("/fylvo/favorites", { method: "DELETE", data: { ids } }, defaultOpts));
}

export function getTags(): ThunkResponse<TagInfo[]> {
  return async (dispatch) => dispatch(send("/fylvo/tags", { method: "GET" }, quiet()));
}

// People in shares with me or by me, most recent first. Older servers do not know it.
export function getContacts(): ThunkResponse<User[]> {
  return async (dispatch) => dispatch(send("/fylvo/contacts", { method: "GET" }, quiet()));
}

// What others shared with me, and what visitors uploaded through my links. Admins also get alerts: the
// server needs help, id says with what.
export interface InboxItem {
  kind: "share" | "upload" | "alert";
  id: string;
  at: string;
  who: string;
  name: string;
  uri: string;
  count: number;
}

export interface InboxResponse {
  now: string;
  items: InboxItem[];
}

export function getInbox(since?: string): ThunkResponse<InboxResponse> {
  return async (dispatch) => dispatch(send("/fylvo/inbox", { method: "GET", params: { since, alerts: true } }, quiet()));
}

// Takes only oneself out of a folder that was shared with people.
export function sendLeaveShare(id: string): ThunkResponse<void> {
  return async (dispatch) =>
    dispatch(send(`/fylvo/shares/${encodeURIComponent(id)}/leave`, { method: "POST" }, defaultOpts));
}

export interface InviteResponse {
  url: string;
  expires: string;
  // False: the account was there already, the link lets its owner set a new password.
  created: boolean;
}

export function sendInvite(email: string, groupId?: number): ThunkResponse<InviteResponse> {
  return async (dispatch) =>
    dispatch(
      send("/admin/fylvo/invite", { method: "POST", data: { email, group_id: groupId || undefined } }, defaultOpts),
    );
}
