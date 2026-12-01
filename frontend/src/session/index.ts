import dayjs from "dayjs";
import { Group, LoginResponse, Token, User } from "../api/user.ts";
import { ColumType } from "../component/FileManager/Explorer/ListView/Column.tsx";
import Boolset from "../util/boolset.ts";
import {
  ErrAccessTokenExpired,
  ErrNoAvailableSessionClass,
  ErrRefreshTokenExpired,
  NoSesssionSelected,
} from "./errors.ts";

export enum UserSettings {
  PreferredDarkMode = "preferred_dark_mode",
  DrawerWidth = "drawer_width",
  PageSize = "page_size",
  Layout = "layout",
  ShowThumb = "show_thumb",
  SortBy = "sort_by",
  SortDirection = "sort_direction",
  ListViewColumns = "list_view_columns",
  UsedCustomizedIconColors = "used_customized_icon_colors",
  UsedCustomizedTagColors = "used_customized_tag_colors",
  UsedTags = "used_tags",
  SubtitleStyle = "subtitleStyle",
  BookLocationPrefix = "book_location_",
  MusicVolume = "music_volume",
  OpenWithPrefix = "open_with_",
  ConcurrentLimit = "concurrent_limit",
  UseAvgSpeed = "use_avg_speed",
  TaskFilter = "task_filter",
  TaskSorter = "task_sorter",
  GalleryWidth = "gallery_width",
  UploadOverwrite = "upload_overwrite",
  TimeZone = "time_zone",
  TreeViewAutoExpand = "tree_view_auto_expand",
  FolderClickAction = "folder_click_action",
}

// Fylvo: the default time zone is the one of the browser.
function browserTimeZone(): string {
  try {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (zone && zone != "Etc/Unknown") {
      return zone;
    }
  } catch (e) {
    // Old browsers without time zone support.
  }
  return "UTC";
}

export const UserSettingsDefault: { [key: string]: any } = {
  [UserSettings.DrawerWidth]: 240,
  [UserSettings.PageSize]: 100,
  [UserSettings.Layout]: "list",
  [UserSettings.ShowThumb]: true,
  [UserSettings.SortBy]: "created_at",
  [UserSettings.SortDirection]: "asc",
  [UserSettings.SubtitleStyle]: {},
  [UserSettings.MusicVolume]: 0.2,
  [UserSettings.ConcurrentLimit]: 5,
  [UserSettings.UseAvgSpeed]: true,
  [UserSettings.TaskFilter]: "default",
  [UserSettings.TaskSorter]: "default",
  [UserSettings.ListViewColumns]: [
    {
      type: ColumType.name,
    },
    {
      type: ColumType.size,
    },
    {
      type: ColumType.date_modified,
    },
  ],
  [UserSettings.GalleryWidth]: 220,
  [UserSettings.UploadOverwrite]: false,
  [UserSettings.TimeZone]: browserTimeZone(),
  [UserSettings.TreeViewAutoExpand]: true,
  [UserSettings.FolderClickAction]: "open",
};

export interface Session extends LoginResponse {
  settings: {
    [key: string]: any;
  };
  signedOut?: boolean;
  // Fylvo: when the account signed in, which tells one sign-in from the next.
  since?: number;
}

export interface SessionState {
  current?: string;
  sessions: { [uid: string]: Session };
  anonymousSettings: { [key: string]: any };
  anonymousUser?: User;
}

const SESSION_KEY = "cloudreve_session";

// Fylvo: sent right before this page ends (see Manager.ended), the last moment to store something.
export const SessionEndingEvent = "fylvo:session-ending";

export class Manager {
  private state: SessionState;

  // Fylvo: a page belongs to the sign-in it was loaded with. When it changes (signed in, signed out, expired),
  // the new one is only stored and the page is loaded anew (reload.ts). Until then this page keeps its account,
  // sends nothing any more and drops every answer (send in api/request.ts), and stores no session.
  public ended = false;

  constructor() {
    this.state = {
      sessions: {},
      anonymousSettings: {},
    };

    this.state = this.stored() ?? this.state;

    // Get user ID `user_hint` from query, find the user and set it as current.
    // if not found, redirect to login page/session, set redirect query to current url without user_hint
    this.handleUserHint();
  }

  private handleUserHint = () => {
    const urlParams = new URLSearchParams(window.location.search);
    const userHint = urlParams.get("user_hint");

    if (!userHint) {
      return;
    }

    // Remove user_hint from URL to build clean path
    urlParams.delete("user_hint");
    const cleanPath = urlParams.toString()
      ? `${window.location.pathname}?${urlParams.toString()}${window.location.hash}`
      : `${window.location.pathname}${window.location.hash}`;

    // Check if we have a valid session for this user
    const session = this.state.sessions[userHint];
    const isValidSession = session && !session.signedOut && !dayjs(session.token.refresh_expires).isBefore(dayjs());

    if (isValidSession && this.state.current === userHint) {
      // Remove user_hint from URL without causing a page reload
      window.history.replaceState({}, "", cleanPath);
    } else {
      // No valid session found, redirect to login/session page
      // Skip if already on session page to avoid infinite redirect
      if (window.location.pathname.startsWith("/session")) {
        window.history.replaceState({}, "", cleanPath);
        return;
      }

      window.location.href = `/session?redirect=${encodeURIComponent(cleanPath)}`;
    }
  };

  public set(key: string, value: any) {
    const uid = this.currentLoginOrNull()?.user.id;
    this.store((state) => {
      const settings = uid ? state.sessions[uid]?.settings : state.anonymousSettings;
      if (settings) {
        settings[key] = value;
      }
    });
  }

  public getWithFallback(key: string): any {
    const res = this.get(key);
    if (res === undefined && UserSettingsDefault[key] !== undefined) {
      return UserSettingsDefault[key];
    }

    return res;
  }

  public get(key: string): any {
    try {
      return this.currentLogin().settings[key];
    } catch (e) {
      if (e instanceof ErrNoAvailableSessionClass || e instanceof NoSesssionSelected) {
        return this.state.anonymousSettings[key];
      }
    }
  }

  // Return current login user or null
  public currentLoginOrNull = (): Session | null => {
    try {
      return this.currentLogin();
    } catch (e) {
      return null;
    }
  };

  // Fylvo: the account of this page, "" for a guest.
  public accountId = (): string => this.currentLoginOrNull()?.user.id ?? "";

  // Fylvo: whether a page loaded now would have the account of this one.
  public isCurrent = (): boolean => this.stored()?.current === this.state.current;

  // Fylvo: whether the account was signed out, also by another tab.
  public isSignedOut = (uid: string): boolean => {
    const session = this.stored()?.sessions[uid];
    return !session || !!session.signedOut;
  };

  // similar to currentLoginOrNull, but anonymous user will be returned if no login user
  public currentUser = (): User | undefined => {
    const login = this.currentLoginOrNull();
    return login ? login.user : this.state.anonymousUser;
  };

  public currentUserGroup = (): Group | undefined => {
    const login = this.currentLoginOrNull();
    return login ? login.user.group : this.state.anonymousUser?.group;
  };

  public currentUserGroupPermission = (): Boolset => {
    return new Boolset(this.currentUserGroup()?.permission);
  };

  public currentLogin = (): Session => {
    if (!this.state.current || this.state.sessions[this.state.current] === undefined) {
      throw new NoSesssionSelected();
    }

    return this.state.sessions[this.state.current];
  };

  public upsert = (session: LoginResponse) => {
    this.end((state) => {
      const settings = state.sessions[session.user.id]?.settings ?? {};
      state.sessions[session.user.id] = { ...session, settings, since: Date.now() };
      state.current = session.user.id;
    });
  };

  public updateUserIfExist = (u: User) => {
    this.store((state) => {
      if (state.sessions[u.id]) {
        state.sessions[u.id].user = u;
      } else if (u.anonymous) {
        state.anonymousUser = u;
      }
    });
  };

  public getAccessToken = async (): Promise<string> => {
    const user = this.currentLogin();
    if (!user) {
      throw new ErrNoAvailableSessionClass();
    }

    // check if token is expired
    const expires = dayjs(user.token.access_expires);
    // add a 10 minutes safe margin
    const ddl = dayjs().add(10, "minute");
    if (expires.isBefore(ddl)) {
      // current access token expired, check if refresh token is expired
      const refreshExpires = dayjs(user.token.refresh_expires);
      if (refreshExpires.isBefore(ddl)) {
        // This session is no longer valid
        this.signOutCurrent(true);
        throw new ErrRefreshTokenExpired(refreshExpires);
      }

      throw new ErrAccessTokenExpired(expires);
    }

    return user.token.access_token;
  };

  public refreshToken(uid: string, token: Token) {
    const user = this.state.sessions[uid];
    if (!user) {
      throw new ErrNoAvailableSessionClass();
    }

    // Fylvo: not into a session another tab has signed out, also when it has signed in again since.
    this.store((state) => {
      const session = state.sessions[uid];
      if (session && !session.signedOut && session.since === user.since) {
        session.token = token;
      }
    });
  }

  // Fylvo: expired: only the sign-in of this page, not one another tab has stored for the account since.
  public signOutCurrent = (expired = false) => {
    const { current } = this.state;
    if (!current) {
      return;
    }

    const { refresh_token } = this.state.sessions[current]?.token ?? {};
    this.end((state) => {
      const session = state.sessions[current];
      if (expired && session && session.token.refresh_token !== refresh_token) {
        return;
      }
      if (state.current === current) {
        state.current = undefined;
      }
      if (session) {
        session.signedOut = true;
        session.token = {
          access_token: "",
          refresh_token: "",
          access_expires: "",
          refresh_expires: "",
        };
      }
    });
  };

  private stored = (): SessionState | undefined => {
    try {
      return JSON.parse(localStorage.getItem(SESSION_KEY) ?? "null") ?? undefined;
    } catch (e) {
      return undefined;
    }
  };

  // Fylvo: only the change is stored, next to what other tabs have stored meanwhile.
  private store = (change: (state: SessionState) => void) => {
    change(this.state);
    if (!this.ended) {
      const state = this.stored() ?? this.state;
      change(state);
      localStorage.setItem(SESSION_KEY, JSON.stringify(state));
    }
  };

  private end = (change: (state: SessionState) => void) => {
    if (this.ended) {
      return;
    }
    window.dispatchEvent(new Event(SessionEndingEvent));
    const state: SessionState = this.stored() ?? JSON.parse(JSON.stringify(this.state));
    change(state);
    localStorage.setItem(SESSION_KEY, JSON.stringify(state));
    this.ended = true;
  };
}

const SessionManager = new Manager();
export default SessionManager;
