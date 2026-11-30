import { ListResponse } from "../api/explorer.ts";

// First pages of the folders seen lately. Opening one of them again shows it at once, while the
// current listing is loaded as always and replaces it. Any change made from this tab drops all.
const maxAge = 5 * 60 * 1000;
const maxFolders = 30;

const lists = new Map<string, { list: ListResponse; uid: string; at: number }>();
let generation = 0;

// A listing that was asked for before a change must not be kept after it.
export const listCacheGeneration = () => generation;

export const dropListCache = () => {
  generation++;
  lists.clear();
};

export const keepList = (path: string, uid: string, list: ListResponse, askedAt: number) => {
  if (askedAt != generation) {
    return;
  }
  lists.delete(path);
  lists.set(path, { list, uid, at: Date.now() });
  if (lists.size > maxFolders) {
    lists.delete(lists.keys().next().value as string);
  }
};

export const keptList = (path: string, uid: string): ListResponse | undefined => {
  const kept = lists.get(path);
  return kept && kept.uid == uid && Date.now() - kept.at < maxAge ? kept.list : undefined;
};
