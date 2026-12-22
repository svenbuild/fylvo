import { freeze } from "@reduxjs/toolkit";

// Fylvo: changes to the large parts of the state. A folder can have 20 000 files, and Immer looks at
// every entry of a list or map again after each change to it. These are made without it: a new list or
// map with the entries of the old one, frozen like everything in the state, so Immer passes over it.

export function appended<T>(list: readonly T[], more: readonly T[]): T[] {
  more.forEach((item) => freeze(item, true));
  return Object.freeze(list.concat(more)) as T[];
}

export function withEntries<T>(map: { [key: string]: T }, entries: Map<string, T>): { [key: string]: T } {
  const next = { ...map };
  entries.forEach((value, key) => (next[key] = freeze(value, true)));
  return Object.freeze(next);
}
