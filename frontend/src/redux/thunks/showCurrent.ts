import { FileResponse } from "../../api/explorer.ts";
import { AppError, listOutdated } from "../../api/request.ts";
import CrUri from "../../util/uri.ts";
import { removeTreeCache } from "../fileManagerSlice.ts";
import { AppThunk } from "../store.ts";
import { loadChild, refreshFileList } from "./filemanager.ts";
import { inConnectedStorage } from "../../api/connected.ts";

// Fylvo: after the server refused files because something else is at their addresses now, the list
// and the folder tree show what is there. Own and shared files only.
export function showCurrent(index: number, files: FileResponse[], refusal: unknown): AppThunk {
  return async (dispatch, getState) => {
    if (!listOutdated(refusal) || files.some((f) => inConnectedStorage(f.path))) {
      return;
    }
    const errors = (refusal as AppError).aggregatedError;
    const refused = files.map((f) => f.path).filter((p) => files.length == 1 || errors?.[p]);
    const { tree, path } = getState().fileManager[index];
    const parents = new Set(refused.filter((p) => tree[p]).map((p) => new CrUri(p).parent().toString()));
    dispatch(removeTreeCache({ index, value: refused }));
    // This lists the open folder for both.
    dispatch(refreshFileList(index));
    parents.forEach((p) => p != path && dispatch(loadChild(index, p, undefined, true)));
  };
}
