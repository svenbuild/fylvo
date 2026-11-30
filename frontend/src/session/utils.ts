import SessionManager, { UserSettings } from "./index.ts";
import { defaultColors, maxRecentColors, maxRecentTags } from "../constants";
import { Tag } from "../component/FileManager/Dialogs/Tags.tsx";
import Boolset from "../util/boolset.ts";
import { User } from "../api/user.ts";

export const addRecentUsedColor = (color: string | undefined, setting: string) => {
  if (!color || defaultColors.includes(color)) return;
  let colors = SessionManager.get(setting) as string[];
  if (!colors) colors = [];
  if (color && !colors.includes(color)) {
    colors.push(color);
    // Trim to maxRecentColors
    if (colors.length > maxRecentColors) {
      colors = colors.slice(colors.length - maxRecentColors);
    }
    SessionManager.set(setting, colors);
  }
};

export interface UsedTags {
  [key: string]: string | null;
}
export const addUsedTags = (tags: Tag[]) => {
  let existing = SessionManager.get(UserSettings.UsedTags) as UsedTags;
  if (!existing) existing = {};

  tags.forEach((tag) => {
    if (existing[tag.key]) {
      delete existing[tag.key];
    }

    existing[tag.key] = tag.color ?? null;
  });

  if (Object.keys(existing).length > maxRecentTags) {
    const removedKeys = Object.keys(existing).slice(0, Object.keys(existing).length - maxRecentTags);
    removedKeys.forEach((key) => {
      delete existing[key];
    });
  }

  SessionManager.set(UserSettings.UsedTags, existing);
};

// Fylvo: the folders files were moved or copied to last, newest first.
const maxRecentTargets = 10;

export const getRecentTargets = (): string[] => SessionManager.get(UserSettings.RecentTargets) ?? [];

export const removeRecentTarget = (uri: string) =>
  SessionManager.set(
    UserSettings.RecentTargets,
    getRecentTargets().filter((r) => r != uri),
  );

export const addRecentTarget = (uri: string) =>
  SessionManager.set(
    UserSettings.RecentTargets,
    [uri, ...getRecentTargets().filter((r) => r != uri)].slice(0, maxRecentTargets),
  );

// Fylvo: where a video goes on. Only for longer videos, not from the very start, and from the start again
// after the end was reached.
const maxVideoPositions = 100;

export const getVideoPosition = (id: string): number | undefined =>
  SessionManager.get(UserSettings.VideoPositions)?.[id];

export const setVideoPosition = (id: string, time: number, duration: number) => {
  if (!(duration > 120)) {
    return;
  }
  const { [id]: known, ...others } = (SessionManager.get(UserSettings.VideoPositions) ?? {}) as Record<string, number>;
  const keep = time > 5 && time < duration * 0.95;
  if (!keep && known === undefined) {
    return;
  }
  const positions = Object.entries(others);
  if (keep) {
    positions.push([id, Math.floor(time)]);
  }
  SessionManager.set(UserSettings.VideoPositions, Object.fromEntries(positions.slice(-maxVideoPositions)));
};

export const GroupBS = (user?: User): Boolset => {
  return new Boolset(user?.group?.permission);
};

export const isTrueVal = (s: string): boolean => {
  return s === "true" || s === "1" || s === "yes" || s === "on";
};
