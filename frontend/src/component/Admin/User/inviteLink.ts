import i18next from "i18next";
import { enqueueSnackbar } from "notistack";
import { InviteResponse, sendInvite } from "../../../api/fylvo.ts";
import { AppThunk } from "../../../redux/store.ts";
import { writeClipboardLater } from "../../../util";
import { DefaultCloseAction } from "../../Common/Snackbar/snackbar.tsx";

// Fylvo: a link with which a person sets the own password and is signed in. Copied right away.
export interface CopiedInvite extends InviteResponse {
  copied: boolean;
  // Whose link it is.
  email: string;
}

// A site whose address was never set in the settings names localhost, which is no use to others.
const reachable = (link: string) => {
  const url = new URL(link, window.location.origin);
  return url.hostname == "localhost" ? window.location.origin + url.pathname + url.search : url.toString();
};

export function copyInvite(email: string, groupId?: number): AppThunk<Promise<CopiedInvite>> {
  return async (dispatch) => {
    const invite = dispatch(sendInvite(email, groupId)).then((res) => ({ ...res, url: reachable(res.url) }));
    const copied = await writeClipboardLater(invite.then((res) => res.url));
    const res = await invite;
    if (copied) {
      enqueueSnackbar({
        message: i18next.t(`dashboard:user.${res.created ? "inviteCopied" : "signInLinkCopied"}`),
        variant: "success",
        action: DefaultCloseAction,
      });
    }
    return { ...res, copied, email };
  };
}
