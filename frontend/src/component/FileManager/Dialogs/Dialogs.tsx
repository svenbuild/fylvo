import DeleteConfirmation from "./DeleteConfirmation.tsx";
import AggregatedErrorDetail from "../../Dialogs/AggregatedErrorDetail.tsx";
import LockConflictDetails from "./LockConflictDetails.tsx";
import Rename from "./Rename.tsx";
import PathSelection from "./PathSelection.tsx";
import Tags from "./Tags.tsx";
import ChangeIcon from "./ChangeIcon.tsx";
import ShareDialog from "./Share/ShareDialog.tsx";
import VersionControl from "./VersionControl.tsx";
import ManageShares from "./Share/ManageShares.tsx";
import StaleVersionConfirm from "./StaleVersionConfirm.tsx";
import SaveAs from "./SaveAs.tsx";
import Photopea from "../../Viewers/Photopea/Photopea.tsx";
import OpenWith from "./OpenWith.tsx";
import Wopi from "../../Viewers/Wopi.tsx";
import CraftViewer from "../../Viewers/Craft/CraftViewer.tsx";
import CodeViewer from "../../Viewers/CodeViewer/CodeViewer.tsx";
import DrawIOViewer from "../../Viewers/DrawIO/DrawIOViewer.tsx";
import MarkdownViewer from "../../Viewers/MarkdownEditor/MarkdownViewer.tsx";
import VideoViewer from "../../Viewers/Video/VideoViewer.tsx";
import PdfViewer from "../../Viewers/PdfViewer.tsx";
import CustomViewer from "../../Viewers/CustomViewer.tsx";
import EpubViewer from "../../Viewers/EpubViewer/EpubViewer.tsx";
import ImageViewer from "../../Viewers/ImageViewer/ImageViewer.tsx";
import CreateNew from "./CreateNew.tsx";
import { useAppSelector } from "../../../redux/hooks.ts";
import { Theme, useMediaQuery } from "@mui/material";
import React, { Component, lazy, ReactNode, Suspense } from "react";
import DirectLinks from "./DirectLinks/DirectLinks.tsx";

// Fylvo: dialogs that only open on demand load their code then, not with the file manager.
const CreateArchive = lazy(() => import("./CreateArchive.tsx"));
const ExtractArchive = lazy(() => import("./ExtractArchive.tsx"));
const CreateRemoteDownload = lazy(() => import("./CreateRemoteDownload.tsx"));
const AdvanceSearch = lazy(() => import("../Search/AdvanceSearch/AdvanceSearch.tsx"));
const ColumnSetting = lazy(() => import("../Explorer/ListView/ColumnSetting.tsx"));
const ExcalidrawViewer = lazy(() => import("../../Viewers/Excalidraw/ExcalidrawViewer.tsx"));
const DirectLinksControl = lazy(() => import("./DirectLinksControl.tsx"));
const ArchivePreview = lazy(() => import("../../Viewers/ArchivePreview/ArchivePreview.tsx"));
const SidebarDialog = lazy(() => import("../Sidebar/SidebarDialog.tsx"));
const DesktopMountSetup = lazy(() => import("./DesktopMountSetup.tsx"));

// A dialog whose code failed to load shows nothing; the file manager stays.
class LoadFailed extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  render() {
    return this.state.failed ? null : this.props.children;
  }
}

const LazyDialog = ({ children }: { children: ReactNode }) => (
  <LoadFailed>
    <Suspense fallback={null}>{children}</Suspense>
  </LoadFailed>
);

const Dialogs = () => {
  const showCreateArchive = useAppSelector((state) => state.globalState.createArchiveDialogOpen);
  const showExtractArchive = useAppSelector((state) => state.globalState.extractArchiveDialogOpen);
  const showRemoteDownload = useAppSelector((state) => state.globalState.remoteDownloadDialogOpen);
  const showAdvancedSearch = useAppSelector((state) => state.globalState.advanceSearchOpen);
  const showListViewColumnSetting = useAppSelector((state) => state.globalState.listViewColumnSettingDialogOpen);
  const directLink = useAppSelector((state) => state.globalState.directLinkDialogOpen);
  const excalidrawViewer = useAppSelector((state) => state.globalState.excalidrawViewer);
  const directLinkManagement = useAppSelector((state) => state.globalState.directLinkManagementDialogOpen);
  const archivePreview = useAppSelector((state) => state.globalState.archiveViewer);
  const desktopMountSetup = useAppSelector((state) => state.globalState.desktopMountSetupDialogOpen);

  const sidebarOpen = useAppSelector((state) => state.globalState.sidebarOpen);
  const isTablet = useMediaQuery((theme: Theme) => theme.breakpoints.down("md"));

  return (
    <>
      <CreateNew />
      <DeleteConfirmation />
      <AggregatedErrorDetail />
      <LockConflictDetails />
      <Rename />
      <PathSelection />
      <Tags />
      <ChangeIcon />
      <ShareDialog />
      <VersionControl />
      <ManageShares />
      <StaleVersionConfirm />
      <SaveAs />
      <Photopea />
      <OpenWith />
      <Wopi />
      <CraftViewer />
      <CodeViewer />
      <DrawIOViewer />
      <MarkdownViewer />
      <VideoViewer />
      <PdfViewer />
      <CustomViewer />
      <EpubViewer />
      <ImageViewer />
      {isTablet && sidebarOpen != undefined && (
        <LazyDialog>
          <SidebarDialog />
        </LazyDialog>
      )}
      {showCreateArchive != undefined && (
        <LazyDialog>
          <CreateArchive />
        </LazyDialog>
      )}
      {showExtractArchive != undefined && (
        <LazyDialog>
          <ExtractArchive />
        </LazyDialog>
      )}
      {showRemoteDownload != undefined && (
        <LazyDialog>
          <CreateRemoteDownload />
        </LazyDialog>
      )}
      {showAdvancedSearch != undefined && (
        <LazyDialog>
          <AdvanceSearch />
        </LazyDialog>
      )}
      {showListViewColumnSetting != undefined && (
        <LazyDialog>
          <ColumnSetting />
        </LazyDialog>
      )}
      {directLink != undefined && <DirectLinks />}
      {excalidrawViewer != undefined && (
        <LazyDialog>
          <ExcalidrawViewer />
        </LazyDialog>
      )}
      {directLinkManagement != undefined && (
        <LazyDialog>
          <DirectLinksControl />
        </LazyDialog>
      )}
      {archivePreview != undefined && (
        <LazyDialog>
          <ArchivePreview />
        </LazyDialog>
      )}
      {desktopMountSetup != undefined && (
        <LazyDialog>
          <DesktopMountSetup />
        </LazyDialog>
      )}
    </>
  );
};

export default Dialogs;
