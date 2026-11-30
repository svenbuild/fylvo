import dayjs from "dayjs";
import i18next from "i18next";
import { enqueueSnackbar } from "notistack";
import { getFileInfo, getFileList, getUserCapacity, sendPatchViewSync } from "../../api/api.ts";
import { ExplorerView, FileResponse, FileType, ListResponse, Metadata } from "../../api/explorer.ts";
import { ConnectedCode, inConnectedStorage } from "../../api/connected.ts";
import { AppError } from "../../api/request.ts";
import { RunAction } from "../../component/Common/Snackbar/snackbar.tsx";
import { ListViewColumnSetting } from "../../component/FileManager/Explorer/ListView/Column.tsx";
import { FileManagerIndex } from "../../component/FileManager/FileManager.tsx";
import { getPaginationState } from "../../component/FileManager/Pagination/PaginationFooter.tsx";
import { Condition, ConditionType } from "../../component/FileManager/Search/AdvanceSearch/Condition.ts";
import { MinPageSize } from "../../component/FileManager/TopBar/ViewOptionPopover.tsx";
import { SelectType, UploadTarget } from "../../component/Uploader/core";
import { Task } from "../../component/Uploader/core/types.ts";
import { uploadPromisePool } from "../../component/Uploader/core/uploader/base.ts";
import { defaultPath } from "../../hooks/useNavigation.tsx";
import { router } from "../../router";
import SessionManager, { UserSettings } from "../../session";
import { getFileLinkedUri, sleep } from "../../util";
import { canModifyFile } from "../../util/permission.ts";
import CrUri, { Filesystem, SearchParam, UriQuery } from "../../util/uri.ts";
import {
  appendListResponse,
  appendTreeCache,
  applyListResponse,
  clearMultiSelectHovered,
  clearSelected,
  closeContextMenu,
  ContextMenuTypes,
  Layouts,
  resetFileManager,
  setCapacity,
  setContextMenu,
  setFmError,
  setFmLoading,
  setGalleryWidth,
  setLayout,
  setListViewColumns,
  setMultiSelectHovered,
  setPage,
  setPageSize,
  setPathProps,
  setSelected,
  setShowThumb,
  setSortOption,
  SingleManager,
} from "../fileManagerSlice.ts";
import {
  closeAdvanceSearch,
  closeImageViewer,
  resetDialogs,
  selectForUpload,
  setAdvanceSearch,
  setPinFileDialog,
  setSearchPopup,
  setShareReadmeDetect,
  setUploadFromClipboardDialog,
  setUploadRawFiles,
} from "../globalStateSlice.ts";
import { ViewersByID } from "../siteConfigSlice.ts";
import { AppThunk } from "../store.ts";
import { promiseId } from "./dialog.ts";
import { longRunningTaskWithSnackbar, openFile, openFileContextMenu } from "./file.ts";
import { queueLoadShareInfo } from "./share.ts";
import { openViewer } from "./viewer.ts";

export function setTargetPath(index: number, path: string): AppThunk {
  return async (dispatch, _getState) => {
    try {
      const crUri = new CrUri(path);
      const pathElements = crUri.elements();
      const pure = crUri.pure_uri(UriQuery.category);
      dispatch(
        setPathProps({
          index,
          value: {
            path,
            path_elements: pathElements,
            path_root: crUri.base(),
            current_fs: crUri.fs(),
            pure_path_with_category: pure.toString().replace(/\/$/, ""),
            pure_path: crUri.pure_uri().toString(),
            path_root_with_category: pure.base(false),
            search_params: crUri.searchParams(),
          },
        }),
      );
    } catch (e) {
      dispatch(
        setFmError({
          index,
          value: e,
        }),
      );
      return;
    }
  };
}

// Fylvo: one counter per file manager, so a slow listing of one is not dropped by another.
const generations: { [index: number]: number } = {};
export const listingGeneration = (index: number) => generations[index];
// Fylvo: the running search of a connected storage, by file manager.
const connectedSearch: { [index: number]: AbortController | undefined } = {};
// Fylvo: the generation of a listing that replaces the shown one, while it is on its way (a next
// page waits for it; the loading flag alone is also set by other work).
const replacing: { [index: number]: number | undefined } = {};
export interface NavigateReconcileOptions {
  next_page?: boolean;
  sync_view?: boolean;
}

export const pageSize = (fm: SingleManager) => {
  let pageSize = Math.max(fm.pageSize, MinPageSize);
  return Math.min(fm.pageSize, fm.list?.props.max_page_size ?? pageSize);
};

export function beforePathChange(index: number): AppThunk {
  return async (dispatch, getState) => {
    const {
      globalState: { imageViewer },
    } = getState();
    if (imageViewer?.open && index == FileManagerIndex.main) {
      dispatch(closeImageViewer());
    }

    dispatch(clearSelected({ index, value: undefined }));
    dispatch(clearMultiSelectHovered({ index, value: undefined }));
  };
}

export function checkReadMeEnabled(index: number): AppThunk {
  return async (dispatch, getState) => {
    const { path, current_fs } = getState().fileManager[index];
    if (path && current_fs == Filesystem.share) {
      try {
        const info = await dispatch(queueLoadShareInfo(new CrUri(path), false));
        dispatch(setShareReadmeDetect(info?.show_readme && info.source_type == FileType.folder));
      } catch (e) {
        dispatch(setShareReadmeDetect(false));
      }
    } else {
      dispatch(setShareReadmeDetect(false));
    }
  };
}

export function checkOpenViewerQuery(index: number): AppThunk {
  return async (dispatch, getState) => {
    const currentUrl = new URL(window.location.href);
    const viewer = currentUrl.searchParams.get("viewer");
    const fileId = currentUrl.searchParams.get("open");
    const version = currentUrl.searchParams.get("version");
    const size = currentUrl.searchParams.get("size");

    // Clear viewer-related query parameters
    currentUrl.searchParams.delete("viewer");
    currentUrl.searchParams.delete("open");
    currentUrl.searchParams.delete("version");
    currentUrl.searchParams.delete("size");
    // Fylvo: the state of the entry stays (router, viewerBack.ts).
    window.history.replaceState(window.history.state, "", currentUrl.toString());

    if (!fileId) {
      return;
    }

    const { files: list, pagination } = getState().fileManager[index]?.list ?? {};
    if (list) {
      debugger;
      // Find readme file from highest to lowest priority
      const found = list.find((file) => file.id === fileId || file.path === fileId);
      if (found) {
        if (viewer && ViewersByID[viewer]) {
          dispatch(openViewer(found, ViewersByID[viewer], parseInt(size ?? "0"), version ?? undefined, true));
        } else {
          dispatch(openFile(index, found));
        }
        return;
      }
    }
  };
}

export function navigateReconcile(index: number, opt?: NavigateReconcileOptions): AppThunk<Promise<void>> {
  return async (dispatch, getState) => {
    const timeNow = dayjs().valueOf();
    const {
      fileManager,
      globalState: { sidebarOpen, imageViewer },
    } = getState();
    const { path, list, pure_path } = fileManager[index];
    if (!path) {
      return;
    }
    // Fylvo: no next page while another listing replaces this one (its cursor belongs to the old).
    if (opt?.next_page && replacing[index] !== undefined) {
      return;
    }

    const currentGeneration = (generations[index] = (generations[index] ?? 0) + 1);
    if (!opt?.next_page) {
      replacing[index] = currentGeneration;
    }
    // Ends this listing's loading (and its "replacing" mark).
    const finish = () => {
      dispatch(setFmLoading({ index, value: false }));
      if (replacing[index] == currentGeneration) {
        replacing[index] = undefined;
      }
    };
    // Fylvo: a search in a connected storage walks the folders on the server (everything below
    // the folder, recursive); only a few such walks run at once there, so one that is no longer
    // wanted (another search or folder) is stopped, which frees its place. Done before any wait,
    // so an older call cannot stop a newer one.
    connectedSearch[index]?.abort();
    const recursive = inConnectedStorage(path) && new CrUri(path).is_search();
    const abort = recursive ? new AbortController() : undefined;
    connectedSearch[index] = abort;
    if (!opt?.next_page) {
      dispatch(setFmLoading({ index, value: true }));
    }
    dispatch(setFmError({ index, value: undefined }));

    if (opt?.sync_view) {
      try {
        await dispatch(syncViewSettings(index));
      } catch (e) {}
      // Fylvo: a newer listing started meanwhile.
      if (currentGeneration != generations[index]) {
        return;
      }
    }

    const currentLogin = SessionManager.currentLoginOrNull();
    const currentView = localCustomView[pure_path ?? ""];
    let useCustomView = currentLogin?.user.disable_view_sync || currentView;

    let listRes: ListResponse | null = null;
    try {
      listRes = await dispatch(
        getFileList(
          {
            next_page_token: opt && opt.next_page ? list?.pagination.next_token : undefined,
            uri: path,
            page: list?.pagination.page ?? undefined,
            recursive: recursive || undefined,
            ...(useCustomView
              ? {
                  page_size: currentView?.page_size ?? pageSize(fileManager[index]),
                  order_by: currentView?.order ?? fileManager[index].sortBy,
                  order_direction: currentView?.order_direction ?? fileManager[index].sortDirection,
                }
              : {}),
          },
          true,
          abort?.signal,
        ),
      );

      // DB sorting has limit on string comparison, so we need to
      // sort by localCompare, if all files in current page is loaded, and sortBy is name.
      const sortBy = listRes.view ? listRes.view.order : currentView?.order;
      const orderDirection = listRes.view ? listRes.view.order_direction : currentView?.order_direction;
      // Fylvo: only a listing that is complete in this answer; a cursor listing continues in
      // the server's order, which a local order of its first page would break.
      if (
        sortBy == "name" &&
        !getPaginationState(list?.pagination).moreItems &&
        !opt?.next_page &&
        !listRes.pagination.next_token
      ) {
        listRes.files = sortByLocalCompare(listRes.files, listRes.mixed_type, orderDirection == "desc");
      }
    } catch (e) {
      if (
        opt?.next_page &&
        e instanceof AppError &&
        e.code == ConnectedCode.ListingGone &&
        currentGeneration == generations[index]
      ) {
        // Fylvo: the server no longer keeps this listing (connected storage); start again.
        finish();
        return dispatch(navigateReconcile(index));
      }
      if (currentGeneration == generations[index]) {
        finish();
        dispatch(
          setFmError({
            index,
            value: e,
          }),
        );
        return;
      }
    } finally {
      // Fylvo: a listing that arrived stays "loading" until it is shown (below), so nothing
      // pages with the old listing's cursor meanwhile.
      if (currentGeneration == generations[index] && !listRes) {
        finish();
      }
    }

    // Check if current request is stale
    if (currentGeneration !== generations[index]) {
      return;
    }

    if (listRes) {
      const fsUri = new CrUri(path);
      dispatch(
        appendTreeCache({
          index,
          value: [listRes.files, fsUri.is_search() ? undefined : path],
        }),
      );

      if (listRes.view) {
        // Apply view setting from cloud
        dispatch(setPageSize({ index, value: listRes.view.page_size }));
        dispatch(
          setSortOption({ index, value: [listRes.view.order ?? "created_at", listRes.view.order_direction ?? "asc"] }),
        );
        if (!currentView) {
          dispatch(setShowThumb({ index, value: !!listRes.view.thumbnail }));
          dispatch(setLayout({ index, value: listRes.view.view ?? Layouts.grid }));
          dispatch(
            setListViewColumns(listRes.view.columns ?? SessionManager.getWithFallback(UserSettings.ListViewColumns)),
          );
          dispatch(
            setGalleryWidth({
              index,
              value: listRes.view.gallery_width ?? SessionManager.getWithFallback(UserSettings.GalleryWidth),
            }),
          );
        }
      }

      if (currentView) {
        // Apply view setting from local cache
        dispatch(setShowThumb({ index, value: !!currentView.thumbnail }));
        dispatch(setLayout({ index, value: currentView.view ?? Layouts.grid }));
        dispatch(
          setListViewColumns(currentView.columns ?? SessionManager.getWithFallback(UserSettings.ListViewColumns)),
        );
        dispatch(
          setGalleryWidth({
            index,
            value: currentView.gallery_width ?? SessionManager.getWithFallback(UserSettings.GalleryWidth),
          }),
        );
      }

      if (opt && opt.next_page) {
        dispatch(appendListResponse({ index, value: listRes }));
      } else {
        if (listRes.pagination.total_items) {
          // check if page is overflow
          const totalPages = Math.ceil(listRes.pagination.total_items / listRes.pagination.page_size) - 1;
          if (listRes.pagination.page > totalPages) {
            finish();
            dispatch(changePage(index, totalPages));
            return;
          }
        }

        // Fill in minimum 150ms for transition animation
        const timeDiff = dayjs().valueOf() - timeNow;
        if (timeDiff > 0 && timeDiff < 140) {
          await sleep(140 - timeDiff);
        }
        // Fylvo: a newer listing started during the pause.
        if (currentGeneration !== generations[index]) {
          return;
        }
        dispatch(applyListResponse({ index, value: listRes }));
      }
      finish();
    }
  };
}

export function loadMorePages(index: number): AppThunk {
  return async (dispatch, getState) => {
    const fm = getState().fileManager[index];
    if (fm.list?.pagination.next_token) {
      dispatch(navigateReconcile(index, { next_page: true }));
    } else {
      dispatch(changePage(index, (fm.list?.pagination.page ?? 0) + 1));
    }
  };
}

export function loadChild(index: number, path: string, beforeLoad?: () => void): AppThunk {
  return async (dispatch, getState) => {
    let listRes: ListResponse | null = null;
    const { fileManager } = getState();
    const current = fileManager[index].tree[path];
    if (current && current.children) {
      return;
    }
    try {
      if (beforeLoad) {
        beforeLoad();
      }
      listRes = await dispatch(
        getFileList({
          page_size: pageSize(fileManager[index]),
          uri: path,
          order_by: fileManager[index].sortBy,
          order_direction: fileManager[index].sortDirection,
        }),
      );
      dispatch(appendTreeCache({ index, value: [listRes.files, path] }));
    } catch (e) {
      console.log(e);
    }
  };
}

export function changePageSize(index: number, pageSize: number): AppThunk {
  return async (dispatch, _getState) => {
    SessionManager.set(UserSettings.PageSize, pageSize);
    dispatch(setPageSize({ index, value: pageSize }));
    dispatch(navigateReconcile(index, { sync_view: true }));
  };
}

export function changePage(index: number, page: number): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(setPage({ index, value: page }));
    dispatch(navigateReconcile(index));
  };
}

export function changeSortOption(index: number, sortBy: string, sortDirection: string): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(setSortOption({ index, value: [sortBy, sortDirection] }));
    SessionManager.set(UserSettings.SortBy, sortBy);
    SessionManager.set(UserSettings.SortDirection, sortDirection);
    dispatch(navigateReconcile(index, { sync_view: true }));
  };
}

export function updateUserCapacity(index: number): AppThunk {
  return async (dispatch, _getState) => {
    if (!SessionManager.currentLoginOrNull()) {
      return;
    }
    try {
      const capacity = await dispatch(getUserCapacity());
      dispatch(setCapacity({ index, value: capacity }));
    } catch (e) {
      console.warn("Failed to load user capacity", e);
    }
  };
}

export function fileHovered(index: number, file: FileResponse, hovered: boolean): AppThunk {
  return async (dispatch, getState) => {
    const fileManager = getState().fileManager[index];
    const hasFileSelected = Object.keys(fileManager.selected).length > 0;
    if (!hasFileSelected && hovered) {
      return;
    }
    dispatch(setMultiSelectHovered({ index, value: [file.path, hovered] }));
  };
}

export function refreshFileList(index: number): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    await dispatch(navigateReconcile(index));
    dispatch(clearSelected({ index, value: undefined }));
  };
}

export function openEmptyContextMenu(index: number, e: React.MouseEvent<HTMLElement>): AppThunk {
  return async (dispatch, _getState) => {
    e.preventDefault();
    const { x, y } = { x: e.clientX, y: e.clientY };
    dispatch(clearSelected({ index, value: undefined }));
    dispatch(
      setContextMenu({
        index,
        value: {
          open: true,
          pos: { x, y },
          type: ContextMenuTypes.empty,
          fmIndex: index,
          targets: undefined,
        },
      }),
    );
  };
}

export function openNewContextMenu(index: number, e: React.MouseEvent<HTMLElement>): AppThunk {
  return async (dispatch, _getState) => {
    e.preventDefault();
    const rect = e.currentTarget.getBoundingClientRect();
    const { x, y } = { x: rect.x, y: rect.bottom };
    dispatch(
      setContextMenu({
        index,
        value: {
          open: true,
          pos: { x, y },
          type: ContextMenuTypes.new,
          fmIndex: index,
          targets: undefined,
        },
      }),
    );
  };
}

export function pinCurrentView(index: number): AppThunk {
  return async (dispatch, getState) => {
    const path = getState().fileManager[index].path;
    dispatch(setPinFileDialog({ open: true, uri: path }));
  };
}

export function navigateToPath(
  index: number,
  path: string,
  file: FileResponse | undefined = undefined,
  newTab: boolean = false,
): AppThunk {
  return async (dispatch, getState) => {
    if (file) {
      path = getFileLinkedUri(file);
    }

    try {
      const crUri = new CrUri(path);
      const currentUser = SessionManager.currentLoginOrNull();
      if (crUri.id() && crUri.fs() == Filesystem.my && currentUser && currentUser.user.id == crUri.id()) {
        crUri.setUsername("");
        path = crUri.toString();
      }
    } catch (e) {}

    if (index == FileManagerIndex.selector) {
      return dispatch(setTargetPath(index, path));
    }

    const s = new URLSearchParams("?path=" + encodeURIComponent(path));
    const uri = "/home?" + s.toString();
    if (newTab) {
      // Open in new tab
      window.open(uri, "_blank");
      return;
    }
    // Fylvo: a search remembers the place it was started from, so removing it leads back there.
    let searchFrom: string | undefined;
    try {
      if (new CrUri(path).is_search()) {
        const current = getState().fileManager[index]?.path;
        searchFrom = current && !new CrUri(current).is_search() ? current : router.state.location.state?.searchFrom;
      }
    } catch (e) {}
    router.navigate(uri, searchFrom ? { state: { searchFrom } } : undefined);
  };
}

export function retrySharePassword(index: number, password: string): AppThunk {
  return async (dispatch, getState) => {
    const { fileManager } = getState();
    const fm = fileManager[index];
    if (!fm.path) {
      return;
    }
    const crUri = new CrUri(fm.path);
    crUri.setPassword(password);
    dispatch(navigateToPath(index, crUri.toString()));
  };
}

export function searchMetadata(
  index: number,
  metaKey: string,
  metaValue?: string,
  newTab?: boolean,
  strongMatch?: boolean,
): AppThunk {
  return async (dispatch, getState) => {
    const { fileManager } = getState();
    const fm = fileManager[index];
    // Fylvo: a filter applies to the folder that is shown (with its subfolders), like the search.
    const base = fm.pure_path ?? fm.path_root;
    if (!base) {
      return;
    }

    const rootUri = new CrUri(base);
    rootUri.addQuery(
      (strongMatch ? UriQuery.metadata_strong_match : UriQuery.metadata_prefix) + metaKey,
      metaValue ?? "",
    );
    dispatch(navigateToPath(index, rootUri.toString(), undefined, newTab));
  };
}

export function uploadClicked(index: number, type: SelectType): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    dispatch(selectForUpload({ type }));
  };
}

export function uploadFromClipboard(index: number): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(closeContextMenu({ index, value: undefined }));
    dispatch(setUploadFromClipboardDialog(true));
  };
}

export function resetFm(index: number): AppThunk {
  return async (dispatch, _getState) => {
    // Fylvo: a running search of this file manager is stopped and its answer dropped.
    connectedSearch[index]?.abort();
    connectedSearch[index] = undefined;
    replacing[index] = undefined;
    generations[index] = (generations[index] ?? 0) + 1;
    dispatch(setFmLoading({ index, value: false }));
    dispatch(resetFileManager(index));
    dispatch(resetDialogs());
  };
}

// Regex to split by spaces, but keep anything in quotes together
const SPACE_RE = / +(?=(?:[^\"]*\"[^\"]*\")*[^\"]*$)/;

// Fylvo: undefined when there is nothing to search for (only spaces).
export const nameSearchUri = (base: string, keyword: string): string | undefined => {
  const name = keyword.split(SPACE_RE).filter((x) => x);
  return name.length > 0 ? new CrUri(base).setSearchParam({ name, case_folding: true }).toString() : undefined;
};

export function quickSearch(index: number, base: string, keyword: string): AppThunk {
  return async (dispatch, _getState) => {
    const uri = nameSearchUri(base, keyword);
    if (!uri) {
      return;
    }
    dispatch(navigateToPath(index, uri));
    dispatch(setSearchPopup(false));
  };
}

export function advancedSearch(index: number, conditions: Condition[]): AppThunk {
  return async (dispatch, _getState) => {
    const params: SearchParam = {};
    let base = "";
    conditions.forEach((condition) => {
      switch (condition.type) {
        case ConditionType.base:
          base = condition.base_uri ?? defaultPath;
          break;
        case ConditionType.name:
          if (condition.names?.length ?? 0 > 0) {
            params.name = condition.names;
            params.name_op_or = condition.name_op_or;
            params.case_folding = condition.case_folding;
          }
          break;
        case ConditionType.type:
          params.type = condition.file_type;
          break;
        case ConditionType.tag:
          if (!params.metadata) {
            params.metadata = {};
          }
          if (condition.tags) {
            condition.tags.forEach((tag) => {
              if (params.metadata) {
                params.metadata[Metadata.tag_prefix + tag] = "";
              }
            });
          }
          break;
        case ConditionType.metadata:
          if (condition.metadata_key && !condition.metadata_strong_match) {
            if (!params.metadata) {
              params.metadata = {};
            }
            params.metadata[condition.metadata_key] = condition.metadata_value ?? "";
          }
          if (condition.metadata_key && condition.metadata_strong_match) {
            if (!params.metadata_strong_match) {
              params.metadata_strong_match = {};
            }
            params.metadata_strong_match[condition.metadata_key] = condition.metadata_value ?? "";
          }
          break;
        case ConditionType.size:
          if (condition.size_gte != undefined || condition.size_lte != undefined) {
            params.size_gte = condition.size_gte;
            params.size_lte = condition.size_lte;
          }
          break;
        case ConditionType.created:
          if (condition.created_gte != undefined || condition.created_lte != undefined) {
            params.created_at_gte = condition.created_gte;
            params.created_at_lte = condition.created_lte;
          }
          break;
        case ConditionType.modified:
          if (condition.updated_gte != undefined || condition.updated_lte != undefined) {
            params.updated_at_gte = condition.updated_gte;
            params.updated_at_lte = condition.updated_lte;
          }
          break;
      }
    });

    const crUri = new CrUri(base);
    // Fylvo: a connected storage is searched by name and type only.
    crUri.setSearchParam(
      inConnectedStorage(base)
        ? { name: params.name, name_op_or: params.name_op_or, case_folding: params.case_folding, type: params.type }
        : params,
    );
    dispatch(navigateToPath(index, crUri.toString()));
    dispatch(closeAdvanceSearch());
  };
}

export function openAdvancedSearch(index: number, initialKeywords?: string): AppThunk {
  return async (dispatch, getState) => {
    const current_base = getState().fileManager[index].pure_path;
    dispatch(setSearchPopup(false));
    dispatch(
      setAdvanceSearch({
        open: true,
        basePath: current_base ?? defaultPath,
        nameCondition: initialKeywords != undefined ? initialKeywords.split(SPACE_RE).filter((x) => x) : undefined,
      }),
    );
  };
}

export function clearSearch(index: number): AppThunk {
  return async (dispatch, getState) => {
    const searchFrom = index == FileManagerIndex.main ? router.state.location.state?.searchFrom : undefined;
    dispatch(navigateToPath(index, searchFrom ?? getState().fileManager[index]?.pure_path ?? defaultPath));
  };
}

export function selectAll(index: number): AppThunk {
  return async (dispatch, getState) => {
    const fm = getState().fileManager[index];
    const { list, path } = fm;
    if (!list) {
      return;
    }
    // Fylvo: also the pages not loaded yet. Not in a connected storage (each page is asked from the
    // provider).
    const pages = getPaginationState(list.pagination);
    const onlyLoaded = index != FileManagerIndex.main || !path || inConnectedStorage(path);
    if (onlyLoaded || pages.usePagination || !pages.moreItems) {
      dispatch(setSelected({ index, value: list.files }));
      if (!onlyLoaded && pages.usePagination) {
        dispatch(offerAllPages(index));
      }
      return;
    }
    await longRunningTaskWithSnackbar(dispatch(loadAllPages(index)), "application:fileManager.selectingAll");
    const now = getState().fileManager[index];
    // What was selected meanwhile (or another folder, which starts with a selection of its own) counts.
    if (now.selected == fm.selected && now.path == path && now.list && !now.list.pagination.next_token) {
      dispatch(setSelected({ index, value: now.list.files }));
    }
  };
}

// Fylvo: loads the rest of an endless list. Ends when the folder changes or a page does not come.
function loadAllPages(index: number): AppThunk<Promise<void>> {
  return async (dispatch, getState) => {
    const path = getState().fileManager[index].path;
    // The list itself may load the same page as it scrolls: that one counts, so wait for it a while.
    for (let waits = 0; waits < 50; ) {
      const token = getState().fileManager[index].list?.pagination.next_token;
      if (!token) {
        return;
      }
      await dispatch(navigateReconcile(index, { next_page: true }));
      const now = getState().fileManager[index];
      if (now.path != path || now.showError) {
        return;
      }
      if (now.list?.pagination.next_token == token) {
        waits++;
        await sleep(200);
      } else {
        waits = 0;
      }
    }
  };
}

// Fylvo: in a folder with numbered pages "select all" takes the shown page, and this message offers
// all of them.
function offerAllPages(index: number): AppThunk {
  return async (dispatch, getState) => {
    const { list, path } = getState().fileManager[index];
    const total = list?.pagination.total_items ?? 0;
    if (!list || !path || total <= list.files.length) {
      return;
    }
    enqueueSnackbar({
      message: i18next.t("application:fileManager.pageSelected", { num: list.files.length, total }),
      variant: "info",
      preventDuplicate: true,
      autoHideDuration: 10000,
      action: RunAction(i18next.t("application:fileManager.selectAllPages", { total }), () =>
        dispatch(selectAllPages(index, path)),
      ),
    });
  };
}

function selectAllPages(index: number, path: string): AppThunk {
  return async (dispatch, getState) => {
    const { sortBy, sortDirection, list, selected } = getState().fileManager[index];
    const load = async () => {
      const files: { [path: string]: FileResponse } = {};
      for (let page = 0; getState().fileManager[index].path == path; page++) {
        const res = await dispatch(
          getFileList({
            uri: path,
            page,
            page_size: list?.props.max_page_size ?? list?.pagination.page_size ?? MinPageSize,
            order_by: sortBy,
            order_direction: sortDirection,
          }),
        );
        res.files.forEach((f) => (files[f.path] = f));
        if (!getPaginationState(res.pagination).moreItems) {
          return Object.values(files);
        }
      }
      return undefined;
    };
    const files = await longRunningTaskWithSnackbar(load(), "application:fileManager.selectingAll");
    const now = getState().fileManager[index];
    if (files && now.path == path && now.selected == selected) {
      dispatch(setSelected({ index, value: files }));
    }
  };
}

export function inverseSelection(index: number): AppThunk {
  return async (dispatch, getState) => {
    const fm = getState().fileManager[index];
    const files = fm.list?.files;
    if (!files) {
      return;
    }
    const selected = Object.values(fm.selected);
    const newSelected = files.filter((file) => !selected.includes(file));
    dispatch(setSelected({ index, value: newSelected }));
  };
}

export function openContextUrlFromUri(index: number, uri: string, e: React.MouseEvent<HTMLElement>): AppThunk {
  return async (dispatch, getState) => {
    // try get file from tree cache
    let file = getState().fileManager[index].tree[uri]?.file;
    if (!file) {
      try {
        file = await dispatch(getFileInfo({ uri }));
      } catch (e) {
        return;
      }
    }

    dispatch(openFileContextMenu(index, file, true, e, ContextMenuTypes.file, false));
  };
}

export function setThumbToggle(index: number, value: boolean): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(setFmLoading({ index, value: true }));
    await dispatch(syncViewSettings(index, undefined, undefined, value));
    dispatch(setShowThumb({ index: index, value: value }));
    SessionManager.set(UserSettings.ShowThumb, value);
    dispatch(setFmLoading({ index, value: false }));
  };
}

export function setLayoutSetting(index: number, value: string): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(setFmLoading({ index, value: true }));
    dispatch(setLayout({ index: index, value: value }));
    SessionManager.set(UserSettings.Layout, value);
    await dispatch(syncViewSettings(index));
    dispatch(setFmLoading({ index, value: false }));
  };
}

let localCustomView: Record<string, ExplorerView> = {};

export const customView = (purePath?: string): ExplorerView | undefined => localCustomView[purePath ?? ""];

export const clearLocalCustomView = () => {
  localCustomView = {};
};

export function syncViewSettings(
  index: number,
  columns?: ListViewColumnSetting[],
  galleryWidth?: number,
  thumbOff?: boolean,
): AppThunk {
  return async (dispatch, getState) => {
    const fm = getState().fileManager[index];
    const currentLogin = SessionManager.currentLoginOrNull();
    if (!fm.list || !fm.pure_path) {
      return;
    }
    const parent = fm.list.parent;
    const crUri = new CrUri(fm.pure_path);
    const shouldUpdatedView =
      currentLogin &&
      !currentLogin.user.disable_view_sync &&
      (parent?.owned ||
        crUri.fs() == Filesystem.trash ||
        crUri.fs() == Filesystem.shared_with_me ||
        crUri.fs() == Filesystem.connected);

    const currentView: ExplorerView = {
      page_size: Math.max(MinPageSize, pageSize(fm)),
      order: fm.sortBy ?? "created_at",
      order_direction: fm.sortDirection ?? "asc",
      view: fm.layout ?? Layouts.grid,
      thumbnail: thumbOff ?? fm.showThumb,
      columns: columns ?? fm.listViewColumns,
      gallery_width: galleryWidth ?? fm.galleryWidth ?? 110,
    };

    if (shouldUpdatedView) {
      await dispatch(
        sendPatchViewSync({
          uri: fm.pure_path,
          view: currentView,
        }),
      );
    } else {
      localCustomView[fm.pure_path] = currentView;
    }
  };
}

export function applyListColumns(index: number, columns: ListViewColumnSetting[]): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(setListViewColumns(columns));
    SessionManager.set(UserSettings.ListViewColumns, columns);
    dispatch(syncViewSettings(index, columns));
  };
}

export function applyGalleryWidth(index: number, width: number): AppThunk {
  return async (dispatch, _getState) => {
    dispatch(setFmLoading({ index, value: true }));
    await dispatch(syncViewSettings(index, undefined, width));
    dispatch(setGalleryWidth({ index, value: width }));
    SessionManager.set(UserSettings.GalleryWidth, width);
    dispatch(setFmLoading({ index, value: false }));
  };
}

// Fylvo: the open folder as a destination of an upload.
export const uploadTarget = ({ pure_path, list }: SingleManager): UploadTarget | undefined =>
  pure_path
    ? {
        path: pure_path,
        policy: list?.storage_policy,
        canReplace: !!list?.parent && canModifyFile(list.parent),
        account: SessionManager.accountId(),
      }
    : undefined;

export function uploadRawFile(files: File): AppThunk<Promise<Task>> {
  return async (dispatch, getState) => {
    const target = uploadTarget(getState().fileManager[FileManagerIndex.main]);
    const id = promiseId();
    return new Promise<Task>((resolve, reject) => {
      uploadPromisePool[id] = { resolve, reject };
      dispatch(
        setUploadRawFiles({
          files: [files],
          promiseId: [id],
          target,
        }),
      );
    });
  };
}

export function sortByLocalCompare(files: FileResponse[], mixed?: boolean, isDesc?: boolean): FileResponse[] {
  if (files.length === 0) {
    return files;
  }

  const descending = isDesc ?? false;

  // If mixed is true, sort all files together
  if (mixed) {
    return files.slice().sort((a, b) => {
      const result = a.name.localeCompare(b.name);
      return descending ? -result : result;
    });
  }

  // If mixed is false, separate folders and files, then sort each part
  const sortedFiles = files.slice();

  // Binary search to find the division between folders and files
  let left = 0;
  let right = sortedFiles.length - 1;
  let divisionIndex = -1;

  // First, we need to find if there's a division at all
  let hasFolder = false;
  let hasFile = false;
  for (const file of sortedFiles) {
    if (file.type === FileType.folder) hasFolder = true;
    if (file.type === FileType.file) hasFile = true;
  }

  if (!hasFolder || !hasFile) {
    // All items are the same type, just sort normally
    return sortedFiles.sort((a, b) => {
      const result = a.name.localeCompare(b.name, navigator.languages[0] || navigator.language, {
        numeric: true,
        ignorePunctuation: true,
      });
      return descending ? -result : result;
    });
  }

  // Find the division using binary search
  // We're looking for the first file (type 0) after folders (type 1)
  while (left <= right) {
    const mid = Math.floor((left + right) / 2);

    if (sortedFiles[mid].type === FileType.folder) {
      // Check if next item is a file
      if (mid + 1 < sortedFiles.length && sortedFiles[mid + 1].type === FileType.file) {
        divisionIndex = mid + 1;
        break;
      }
      left = mid + 1;
    } else {
      // This is a file, look left for the division
      if (mid === 0 || sortedFiles[mid - 1].type === FileType.folder) {
        divisionIndex = mid;
        break;
      }
      right = mid - 1;
    }
  }

  // If no clear division found, fallback to linear search
  if (divisionIndex === -1) {
    for (let i = 0; i < sortedFiles.length; i++) {
      if (sortedFiles[i].type === FileType.file) {
        divisionIndex = i;
        break;
      }
    }
  }

  let folders: FileResponse[] = [];
  let filesOnly: FileResponse[] = [];

  if (divisionIndex === -1) {
    // All are folders
    folders = sortedFiles;
  } else if (divisionIndex === 0) {
    // All are files
    filesOnly = sortedFiles;
  } else {
    // Split into folders and files
    folders = sortedFiles.slice(0, divisionIndex);
    filesOnly = sortedFiles.slice(divisionIndex);
  }

  // Sort folders by name
  folders.sort((a, b) => {
    const result = a.name.localeCompare(b.name, navigator.languages[0] || navigator.language, {
      numeric: true,
      ignorePunctuation: true,
    });
    return descending ? -result : result;
  });

  // Sort files by name
  filesOnly.sort((a, b) => {
    const result = a.name.localeCompare(b.name, navigator.languages[0] || navigator.language, {
      numeric: true,
      ignorePunctuation: true,
    });
    return descending ? -result : result;
  });

  // Return folders first, then files
  return [...folders, ...filesOnly];
}
