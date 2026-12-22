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

// Freezes a map that was made as a plain copy and changed.
export function frozenMap<T>(map: { [key: string]: T }): { [key: string]: T } {
  return freeze(map, true);
}

// Finds the first row with an address, in a list whose rows are changed meanwhile. For many lookups it
// remembers where each address is, unless two rows have the same one.
export function rowFinder(rows: readonly { path: string }[], lookups: number) {
  let places: Map<string, number> | undefined;
  if (lookups > 10) {
    places = new Map(rows.map((row, i) => [row.path, i]));
    if (places.size < rows.length) {
      places = undefined;
    }
  }
  return {
    find: (path: string) => (places ? places.get(path) ?? -1 : rows.findIndex((row) => row.path == path)),
    moved: (row: number, from: string, to: string) => {
      if (!places || from == to) {
        return;
      }
      if (places.has(to)) {
        places = undefined;
      } else {
        places.delete(from);
        places.set(to, row);
      }
    },
  };
}
