import SessionManager from "./index.ts";

// Fylvo: what is noted by the way, per account in a place of its own in this browser. Not with the settings:
// those are stored together with the sign-in of this tab, which would take back what another tab signed in
// or out meanwhile.
export enum Noted {
  // The folders files were moved or copied to last, newest first.
  RecentTargets = "recent_targets",
  // Where long videos were stopped, by file, the latest last.
  VideoPositions = "video_positions",
  // Until when the account has looked at what is new (the server's time).
  InboxSeen = "inbox_seen",
  // Which of the server's open problems an admin has looked at.
  AlertsSeen = "alerts_seen",
}

const storeKey = (what: Noted) => `fylvo_${what}_${SessionManager.accountId()}`;

export const getNoted = <T>(what: Noted): T | undefined => {
  try {
    return JSON.parse(localStorage.getItem(storeKey(what)) ?? "null") ?? undefined;
  } catch (e) {
    return undefined;
  }
};

export const setNoted = <T>(what: Noted, value: T) => {
  try {
    localStorage.setItem(storeKey(what), JSON.stringify(value));
  } catch (e) {
    // No room left.
  }
};
