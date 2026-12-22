import { Middleware } from "@reduxjs/toolkit";
import { FileResponse } from "../api/explorer.ts";
import { fileUpdated, removeTreeCache } from "./fileManagerSlice.ts";

// Fylvo: the thumbnails known by now, for each file manager and address of a file. They are not in the
// state: nothing is drawn from here (a row keeps the address it got), and in a folder with thousands of
// files each thumbnail that arrived held up the page for longer than a frame.

export interface Thumb {
  src: string;
  expires?: string;
  // The version (primary entity) the thumbnail was made for.
  entity?: string;
  // The thumbnail of this version could not be loaded.
  failed?: boolean;
}

const limit = 50000;
const thumbs = new Map<string, Thumb>();
const key = (index: number, path: string) => `${index}|${path}`;

export const knownThumb = (index: number, file: FileResponse): Thumb | undefined => thumbs.get(key(index, file.path));

export function rememberThumb(index: number, path: string, thumb: Thumb) {
  thumbs.delete(key(index, path));
  thumbs.set(key(index, path), thumb);
  if (thumbs.size > limit) {
    // The one kept for the longest time.
    thumbs.delete(thumbs.keys().next().value as string);
  }
}

export const forgetThumbs = (index: number, paths: string[]) =>
  paths.forEach((path) => thumbs.delete(key(index, path)));

// A file that has changed or is gone from the state is asked for its thumbnail again.
export const thumbMiddleware: Middleware = () => (next) => (action) => {
  if (fileUpdated.match(action)) {
    const paths = action.payload.value.map((v) => v.oldPath);
    [0, 1].forEach((index) => forgetThumbs(index, paths));
  } else if (removeTreeCache.match(action)) {
    forgetThumbs(action.payload.index, action.payload.value);
  }
  return next(action);
};
