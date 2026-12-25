import { Box, useMediaQuery, useTheme } from "@mui/material";
import React, { RefCallback, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useState } from "react";
import { AreaLayout, useAreaSelection } from "../../../hooks/areaSelection.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { ConfigLoadState } from "../../../redux/siteConfigSlice.ts";
import { openEmptyContextMenu } from "../../../redux/thunks/filemanager.ts";
import { loadSiteConfig } from "../../../redux/thunks/site.ts";
import CircularProgress from "../../Common/CircularProgress.tsx";
import { RadiusFrame } from "../../Frame/RadiusFrame.tsx";
import ExplorerError from "./ExplorerError.tsx";
import GridView, { FmFile } from "./GridView/GridView.tsx";

import { Layouts } from "../../../redux/fileManagerSlice.ts";
import { SearchParam } from "../../../util/uri.ts";
import { FileManagerIndex } from "../FileManager.tsx";
import { FmIndexContext } from "../FmIndexContext.tsx";
import EmptyFileList, { SearchLimitReached } from "./EmptyFileList.tsx";
import GalleryView from "./GalleryView/GalleryView.tsx";
import { ListViewColumn } from "./ListView/Column.tsx";
import ListView from "./ListView/ListView.tsx";
import SingleFileView from "./SingleFileView.tsx";
import { ConnectedIncomplete, ConnectedOmitted } from "../Connected/ConnectedMark.tsx";

export const ExplorerPage = {
  Error: 1,
  Loading: 2,
  GridView: 0,
  SingleFileView: 3,
  Empty: 4,
  ListView: 5,
  GalleryView: 6,
};

export interface FileBlockProps {
  showThumb?: boolean;
  file: FmFile;
  isDragging?: boolean;
  isDropOver?: boolean;
  dragRef?: RefCallback<any>;
  index?: number;
  search?: SearchParam;
  columns?: ListViewColumn[];
  boxHeight?: number;
}

// A list that is there sooner (ms) comes without a spinner before it.
const spinnerDelay = 200;

const Explorer = () => {
  const dispatch = useAppDispatch();
  const theme = useTheme();
  const isTouch = useMediaQuery("(pointer: coarse)");
  const isMobile = useMediaQuery(theme.breakpoints.down("sm"));
  const fmIndex = useContext(FmIndexContext);
  const loading = useAppSelector((state) => state.fileManager[fmIndex].loading);
  const path = useAppSelector((state) => state.fileManager[fmIndex].path);
  const pageNumber = useAppSelector((state) => state.fileManager[fmIndex].list?.pagination.page);
  const sortBy = useAppSelector((state) => state.fileManager[fmIndex].sortBy);
  const sortDirection = useAppSelector((state) => state.fileManager[fmIndex].sortDirection);
  const error = useAppSelector((state) => state.fileManager[fmIndex].error);
  const showError = useAppSelector((state) => state.fileManager[fmIndex].showError);
  const singleFileView = useAppSelector((state) => state.fileManager[fmIndex].list?.single_file_view);
  const explorerConfigLoading = useAppSelector((state) => state.siteConfig.explorer.loaded);
  const files = useAppSelector((state) => state.fileManager[fmIndex].list?.files);
  const recursion_limit_reached = useAppSelector((state) => state.fileManager[fmIndex].list?.recursion_limit_reached);
  const layout = useAppSelector((state) => state.fileManager[fmIndex].layout);

  const selectContainerRef = React.useRef<HTMLElement | null>(null);

  useEffect(() => {
    dispatch(loadSiteConfig("explorer"));
  }, []);

  const index = useMemo(() => {
    if (showError) {
      return ExplorerPage.Error;
    } else if (loading || explorerConfigLoading == ConfigLoadState.NotLoaded) {
      return ExplorerPage.Loading;
    } else {
      if (files?.length === 0) {
        return ExplorerPage.Empty;
      }

      if (singleFileView && fmIndex == FileManagerIndex.main) {
        return ExplorerPage.SingleFileView;
      }

      switch (layout) {
        case Layouts.grid:
          return ExplorerPage.GridView;
        case Layouts.list:
          return ExplorerPage.ListView;
        case Layouts.gallery:
          return ExplorerPage.GalleryView;
        default:
          return ExplorerPage.GridView;
      }
    }
  }, [loading, showError, explorerConfigLoading, singleFileView, fmIndex, files?.length, layout]);

  // Fylvo: what is drawn. While another folder loads, nothing; the same one stays until it is there again.
  // The spinner comes only if that takes longer.
  const waiting = index == ExplorerPage.Loading;
  const key = `${index} ${pageNumber} ${sortBy} ${sortDirection} ${path}`;
  const [shown, setShown] = useState({ index, path, key });
  if (!waiting && shown.key != key) {
    setShown({ index, path, key });
  }
  const [slow, setSlow] = useState(false);
  useEffect(() => {
    if (waiting) {
      const timer = setTimeout(() => setSlow(true), spinnerDelay);
      return () => {
        clearTimeout(timer);
        setSlow(false);
      };
    }
  }, [waiting]);
  const page = waiting && !slow && shown.path == path ? shown.index : index;
  const view = page == ExplorerPage.Loading ? `loading ${slow}` : shown.key;

  const viewRef = React.useRef<HTMLElement>();
  useLayoutEffect(() => {
    selectContainerRef.current?.scrollTo(0, 0);
    viewRef.current?.animate?.({ opacity: [0, 1] }, { duration: 150, easing: "cubic-bezier(0.4, 0, 0.2, 1)" });
  }, [view]);

  const openedAt = React.useRef(0);
  useLayoutEffect(() => {
    openedAt.current = performance.now();
  }, [shown.path]);
  // The second click of a double click on a folder would hit a file of the new one. Not when the first
  // click was here as well.
  const onClickCapture = (e: React.MouseEvent<HTMLElement>) => {
    if (e.detail < 2) {
      openedAt.current = -Infinity;
    } else if (performance.now() - openedAt.current < 500) {
      e.stopPropagation();
    }
  };

  const enableAreaSelection = index == ExplorerPage.GridView;

  const gridLayout: AreaLayout = React.useRef(undefined);
  const [handleMouseDown, handleMouseUp, handleMouseMove] = useAreaSelection(
    selectContainerRef,
    fmIndex,
    enableAreaSelection,
    gridLayout,
  );

  const onContextMenu = useCallback(
    (e: React.MouseEvent<HTMLElement>) => {
      if (index == ExplorerPage.Error || index == ExplorerPage.Loading) return;
      dispatch(openEmptyContextMenu(fmIndex, e));
    },
    [dispatch, index],
  );

  return (
    <RadiusFrame
      withBorder={!isMobile}
      square={isMobile}
      sx={{ flex: "1 1 0", minWidth: 0, overflow: "auto" }}
      ref={selectContainerRef}
      onContextMenu={onContextMenu}
      onMouseDown={isMobile || isTouch ? undefined : handleMouseDown}
      onMouseUp={isMobile || isTouch ? undefined : handleMouseUp}
      onMouseMove={isMobile || isTouch ? undefined : handleMouseMove}
    >
      <Box
        key={view}
        ref={viewRef}
        onClickCapture={onClickCapture}
        onDoubleClickCapture={onClickCapture}
        sx={{ height: "100%" }}
      >
        {page == ExplorerPage.Error && <ExplorerError error={error} />}
        {page == ExplorerPage.Loading && (
          <Box
            sx={{
              height: "100%",
              display: "flex",
              justifyContent: "center",
              alignItems: "center",
            }}
          >
            {slow && <CircularProgress />}
          </Box>
        )}
        {(page == ExplorerPage.GridView ||
          page == ExplorerPage.ListView ||
          page == ExplorerPage.GalleryView ||
          page == ExplorerPage.Empty) && <ConnectedIncomplete sx={{ px: 2, pt: 1 }} />}
        {page == ExplorerPage.GridView && <GridView layoutRef={gridLayout} />}
        {page == ExplorerPage.SingleFileView && <SingleFileView />}
        {page == ExplorerPage.Empty && <EmptyFileList />}
        {page == ExplorerPage.ListView && <ListView />}
        {page == ExplorerPage.GalleryView && <GalleryView />}
        {(page == ExplorerPage.GridView || page == ExplorerPage.GalleryView) && (
          <ConnectedOmitted sx={{ px: 2, pb: 1 }} />
        )}
        {recursion_limit_reached && (page == ExplorerPage.GridView || page == ExplorerPage.GalleryView) && (
          <Box sx={{ px: 2, pb: 1 }}>
            <SearchLimitReached />
          </Box>
        )}
      </Box>
    </RadiusFrame>
  );
};

export default Explorer;
