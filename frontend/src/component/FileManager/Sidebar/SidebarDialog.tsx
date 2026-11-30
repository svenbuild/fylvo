import { Dialog, Slide } from "@mui/material";
import { TransitionProps } from "@mui/material/transitions";
import { forwardRef, useCallback, useEffect, useState } from "react";
import { getFileInfo } from "../../../api/api.ts";
import { FileResponse } from "../../../api/explorer.ts";
import { closeSidebar } from "../../../redux/globalStateSlice.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { useViewerBack } from "../../Viewers/viewerBack.ts";
import { FileManagerIndex } from "../FileManager.tsx";
import { SideBarProps } from "./Sidebar.tsx";
import SidebarContent from "./SidebarContent.tsx";
import { rowUnsupported } from "../Connected/ConnectedMark.tsx";

const Transition = forwardRef(function Transition(
  props: TransitionProps & {
    children: React.ReactElement<unknown>;
  },
  ref: React.Ref<unknown>,
) {
  return <Slide direction="up" ref={ref} {...props} />;
});

const SidebarDialog = ({ inPhotoViewer }: SideBarProps) => {
  const dispatch = useAppDispatch();
  const sidebarOpen = useAppSelector((state) => state.globalState.sidebarOpen);
  const sidebarTarget = useAppSelector((state) => state.globalState.sidebarTarget);
  // Fylvo: of the open folder, or of a picture opened from elsewhere; not on other pages.
  const imageOpen = useAppSelector((state) => !!state.globalState.imageViewer?.open);
  const folderOpen = useAppSelector((state) => !!state.fileManager[FileManagerIndex.main].path);
  const open = !!sidebarOpen && (imageOpen || folderOpen);
  // What is hidden behind the details: Back leads to it.
  useViewerBack(open, () => dispatch(closeSidebar()));
  // They do not come back with the next picture or folder.
  useEffect(() => {
    if (sidebarOpen && !open) {
      dispatch(closeSidebar());
    }
  }, [sidebarOpen, open]);
  // null: not valid, undefined: not loaded, FileResponse: loaded
  const [target, setTarget] = useState<FileResponse | undefined | null>(undefined);

  const loadExtendedInfo = useCallback(
    (path: string) => {
      dispatch(
        getFileInfo({
          uri: path,
          extended: true,
        }),
      ).then((res) => {
        setTarget((r) => ({ ...res, capability: r?.capability }));
      });
    },
    [target, dispatch, setTarget],
  );

  useEffect(() => {
    if (sidebarTarget && sidebarOpen) {
      if (typeof sidebarTarget === "string") {
      } else {
        setTarget(sidebarTarget);
        // Fylvo: a row of a connected storage that cannot be used has no details to load.
        if (!rowUnsupported(sidebarTarget)) {
          loadExtendedInfo(sidebarTarget.path);
        }
      }
    } else {
      setTarget(null);
    }
  }, [sidebarTarget, setTarget]);

  return (
    <Dialog
      fullScreen
      TransitionComponent={Transition}
      open={open}
      onClose={() => {
        dispatch(closeSidebar());
      }}
    >
      <SidebarContent inPhotoViewer={inPhotoViewer} target={target} setTarget={setTarget} />
    </Dialog>
  );
};

export default SidebarDialog;
