import i18next from "i18next";
import { knownLanguage } from "../../i18n.ts";
import { enqueueSnackbar } from "notistack";
import { getUserInfo, sendSignout } from "../../api/api.ts";
import { LoginResponse, User } from "../../api/user.ts";
import { DefaultCloseAction } from "../../component/Common/Snackbar/snackbar.tsx";
import SessionManager from "../../session";
import { clearDrafts } from "../../session/drafts.ts";
import { downloading, loadAnew } from "../../session/reload.ts";
import { closeDesktopMountSetupDialog, setUserInfoCache } from "../globalStateSlice.ts";
import { AppThunk } from "../store.ts";
import { confirmOperation } from "./dialog.ts";
import { longRunningTaskWithSnackbar } from "./file.ts";

// Fylvo: before the account changes: an upload or download that runs and unsaved changes would be lost. Uploads
// and editors tell the browser when it asks, so they are asked the same way. Rejects when the user wants to stay.
export function confirmLeaving(): AppThunk<Promise<void>> {
  return async (dispatch) => {
    if (downloading() || !window.dispatchEvent(new Event("beforeunload", { cancelable: true }))) {
      await dispatch(confirmOperation(i18next.t("application:login.leaveConfirm")));
    }
  };
}

// Fylvo: a place on this site, as the complete address that was checked: its path alone can lead elsewhere (//).
const ownPage = (url: string | null): string | undefined => {
  try {
    const { href } = new URL(url ?? "", window.location.origin);
    return url && href.startsWith(window.location.origin + "/") ? href : undefined;
  } catch (e) {
    return undefined;
  }
};

// Fylvo: the page is loaded anew with the account, so nothing of the one before goes on (SessionManager.ended).
export function refreshUserSession(
  session: LoginResponse,
  redirect: string | null,
  notice?: string,
): AppThunk<Promise<void>> {
  return async (dispatch) => {
    try {
      await dispatch(confirmLeaving());
    } catch (e) {
      return;
    }
    SessionManager.upsert(session);
    if (session.user.language) {
      i18next.changeLanguage(knownLanguage(session.user.language));
    }
    // Without a redirect the start page of the account decides where to go.
    loadAnew(ownPage(redirect) ?? "/", { agreed: true, notice });
  };
}

export function loadUserInfo(uid: string): AppThunk<Promise<User>> {
  return async (dispatch, getState) => {
    const userInfoCache = getState().globalState.userInfoCache;
    if (userInfoCache[uid]) {
      return userInfoCache[uid];
    }

    const user = await dispatch(getUserInfo(uid));
    dispatch(setUserInfoCache([uid, user]));
    return user;
  };
}

export function signout(): AppThunk<void> {
  return async (dispatch, _getState) => {
    const current = SessionManager.currentLoginOrNull();
    if (!current) {
      return;
    }

    try {
      await dispatch(confirmLeaving());
    } catch (e) {
      return;
    }

    await longRunningTaskWithSnackbar(
      dispatch(sendSignout({ refresh_token: current.token.refresh_token })),
      "application:login.signingOut",
    );

    SessionManager.signOutCurrent();
    clearDrafts(current.user.id);
    loadAnew("/session", { agreed: true });
  };
}

export function openDesktopCallback(code: string, state: string, displayName?: string, path?: string): AppThunk<void> {
  return async (dispatch, _getState) => {
    // Only add params if they are defined, to avoid undefined values in URLSearchParams
    const params: Record<string, string> = {
      state,
      code,
      user_id: SessionManager.currentLoginOrNull()?.user.id ?? "",
    };
    if (path !== undefined) {
      params["path"] = path;
    }
    if (displayName !== undefined) {
      params["name"] = displayName;
    }

    const search = new URLSearchParams(params);
    // Fylvo Desktop registers the fylvo:// deep link.
    window.location.href = `fylvo://mount?${search.toString()}`;
    dispatch(closeDesktopMountSetupDialog());
    enqueueSnackbar({
      message: i18next.t("fileManager.continueInDesktop"),
      variant: "default",
      action: DefaultCloseAction,
    });
  };
}
