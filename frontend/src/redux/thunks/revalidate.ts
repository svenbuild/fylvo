import { getFileList } from "../../api/api.ts";
import { inConnectedStorage } from "../../api/connected.ts";
import { FileResponse, ListResponse } from "../../api/explorer.ts";
import { inlineRenaming } from "../../component/FileManager/Explorer/useInlineRename.ts";
import { getPaginationState } from "../../component/FileManager/Pagination/PaginationFooter.tsx";
import SessionManager from "../../session";
import { sortByLocalCompare } from "../../util/sortFiles.ts";
import CrUri from "../../util/uri.ts";
import { appendTreeCache, applyListResponse, setSelected } from "../fileManagerSlice.ts";
import { AppThunk } from "../store.ts";
import { customView, listingGeneration, navigateReconcile, pageSize } from "./filemanager.ts";

// Fylvo: the open folder is loaded again without hiding it, when the user comes back to the tab or the
// connection is back. The selection and the place in the list stay.

// As many pages of an endless list as are loaded again at most; a longer list is left as it is.
const maxPages = 10;
// Not more often than this.
const minInterval = 10 * 1000;

let lastRun = 0;

export function revalidateFolder(index: number): AppThunk<Promise<void>> {
  return async (dispatch, getState) => {
    const {
      fileManager: { [index]: fm },
      globalState: { imageViewer },
    } = getState();
    const { path, list, pure_path } = fm;
    if (!path || Date.now() - lastRun < minInterval) {
      return;
    }
    if (fm.showError) {
      lastRun = Date.now();
      await dispatch(navigateReconcile(index));
      return;
    }
    // Not while a name is typed or pictures of the folder are looked at; a storage at a provider only as
    // far as one request goes.
    const loadedPages = list ? Math.ceil(list.files.length / Math.max(list.pagination.page_size, 1)) : 0;
    const connected = inConnectedStorage(path);
    if (
      !list ||
      fm.loading ||
      imageViewer?.open ||
      inlineRenaming(index) ||
      (connected && (new CrUri(path).is_search() || loadedPages > 1 || list.pagination.next_token)) ||
      loadedPages > maxPages
    ) {
      return;
    }

    lastRun = Date.now();
    const generation = listingGeneration(index);
    // Asked for as it was shown.
    const view = customView(pure_path);
    const asked =
      view || SessionManager.currentLoginOrNull()?.user.disable_view_sync
        ? {
            page_size: view?.page_size ?? pageSize(fm),
            order_by: view?.order ?? fm.sortBy,
            order_direction: view?.order_direction ?? fm.sortDirection,
          }
        : {};
    let last: ListResponse | undefined;
    let files: FileResponse[] = [];
    try {
      do {
        last = await dispatch(
          getFileList({
            uri: path,
            page: list.pagination.page,
            ...asked,
            next_page_token: last?.pagination.next_token,
          }),
        );
        files = [...files, ...last.files];
      } while (last.pagination.next_token && files.length < list.files.length);
    } catch (e) {
      // The list stays as it is.
      return;
    }

    const { order, order_direction } = last.view ?? view ?? {};
    if (order == "name" && loadedPages <= 1 && !getPaginationState(last.pagination).moreItems) {
      files = sortByLocalCompare(files, last.mixed_type, order_direction == "desc");
    }

    const now = getState().fileManager[index];
    if (
      listingGeneration(index) != generation ||
      now.path != path ||
      // Changed here meanwhile: the answer may be from before that.
      now.list !== list ||
      inlineRenaming(index) ||
      getState().globalState.imageViewer?.open ||
      // Also the pages: more files than the shown page holds change only them.
      JSON.stringify([now.list.files, now.list.pagination]) == JSON.stringify([files, last.pagination])
    ) {
      return;
    }

    // Selected files stay selected, also under a new name. One that was in the list and is gone does not;
    // one from a page that is not shown does.
    const byId = new Map(files.map((f) => [f.id, f]));
    const shown = new Set(now.list.files.map((f) => f.id));
    const selected = Object.values(now.selected).flatMap((f) => byId.get(f.id) ?? (shown.has(f.id) ? [] : [f]));
    dispatch(appendTreeCache({ index, value: [files, new CrUri(path).is_search() ? undefined : path] }));
    dispatch(applyListResponse({ index, value: { ...now.list, ...last, files } }));
    dispatch(setSelected({ index, value: selected }));
  };
}
