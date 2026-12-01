// Fylvo: what needs space in the account.
import { FileResponse } from "./explorer.ts";
import { defaultOpts, send, ThunkResponse } from "./request.ts";

export type SpaceList = "folders" | "files" | "versions";

export interface SpacePart {
  kind: string;
  size: number;
  files: number;
}

export interface SpaceItem extends Pick<FileResponse, "id" | "name" | "path" | "size"> {
  // The files in a folder, or the older versions of a file.
  count?: number;
}

export interface SpaceResponse extends Record<SpaceList, SpaceItem[]> {
  // Not there yet, to be asked again.
  counting?: boolean;
  // Not all of the trash was read.
  trash_partial?: boolean;
  // Files with the same content can be listed.
  duplicates?: boolean;
  calculated_at: string;
  used: number;
  // They add up to what is used.
  parts: SpacePart[];
}

// refresh counts anew; otherwise a result of the last minutes is used.
export function getSpace(refresh: boolean): ThunkResponse<SpaceResponse> {
  return async (dispatch) => dispatch(send("/fylvo/space", { method: "GET", params: { refresh } }, { ...defaultOpts }));
}

export interface DuplicateGroup {
  size: number;
  files: SpaceItem[];
  // There are more than those.
  more?: boolean;
}

export function getDuplicates(): ThunkResponse<{ groups: DuplicateGroup[] }> {
  return async (dispatch) => dispatch(send("/fylvo/duplicates", { method: "GET" }, { ...defaultOpts }));
}
