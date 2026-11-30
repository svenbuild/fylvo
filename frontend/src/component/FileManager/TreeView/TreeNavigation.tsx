import { Box, Collapse, Fade } from "@mui/material";

import { ChevronRight, ExpandMore } from "@mui/icons-material";
import { TreeView } from "@mui/x-tree-view";
import React, { useDeferredValue, useEffect } from "react";
import { shallowEqual } from "react-redux";
import { TransitionGroup } from "react-transition-group";
import { defaultPath, defaultSharedWithMePath, defaultTrashPath } from "../../../hooks/useNavigation.tsx";
import { useAppSelector } from "../../../redux/hooks.ts";
import SessionManager, { UserSettings } from "../../../session";
import CrUri, { Filesystem } from "../../../util/uri.ts";
import { FileManagerIndex } from "../FileManager.tsx";
import { FmIndexContext } from "../FmIndexContext.tsx";
import Pinned, { usePinned } from "./Pinned.tsx";
import TreeFiles from "./TreeFiles.tsx";
import CustomSidebar from "./CustomSidebar.tsx";
import { connectedRootUri } from "../../../api/connected.ts";
import { useConnectedStorages } from "../Connected/useConnectedStorages.ts";

export interface TreeNavigationProps {
  scrollRef?: React.MutableRefObject<HTMLElement | undefined>;
  index?: number;
  hideWithDrawer?: boolean;
  disableSharedWithMe?: boolean;
  disableTrash?: boolean;
  // Fylvo: the connected storages of the account, as targets of a copy or a move.
  showConnected?: boolean;
}

const TreeNavigation = React.memo(
  ({ index = 0, scrollRef, hideWithDrawer, disableSharedWithMe, disableTrash, showConnected }: TreeNavigationProps) => {
    const props = useAppSelector(
      (s) => ({
        base: s.fileManager[index].path_root,
        path: s.fileManager[index].pure_path_with_category,
        currentFs: s.fileManager[index].current_fs,
        elements: s.fileManager[index].path_elements,
      }),
      shallowEqual,
    );
    // The file list is drawn first, the tree (many items, all of them redrawn) right after it.
    const { base, path, currentFs, elements } = useDeferredValue(props);
    const drawerOpen = useAppSelector((s) => s.globalState.drawerOpen);
    const [expanded, setExpanded] = React.useState<string[]>([]);

    useEffect(() => {
      const res: string[] = [];
      if (path) {
        const p = new CrUri(path);
        if (p.is_search()) {
          return;
        }
      }
      if (base && elements) {
        const b = new CrUri(base);
        res.push(base);
        elements.forEach((element) => {
          b.join(element);
          res.push(b.toString());
        });
      }
      if (SessionManager.getWithFallback(UserSettings.TreeViewAutoExpand)) {
        setExpanded((e) => [...new Set([...e, ...res])]);
      }
    }, [path, base, elements]);

    // Fylvo: the main sidebar follows the account's arrangement once it is loaded.
    const sidebarItems = useAppSelector((s) => s.fylvo.prefs?.sidebar.items);
    const pinned = usePinned();
    const alreadyPinned = base && pinned && pinned.find((p) => p.uri == base);
    const showShareTree = base && currentFs && currentFs == Filesystem.share && !alreadyPinned;

    useEffect(() => {
      if (showShareTree && scrollRef && scrollRef.current) {
        scrollRef.current?.scrollTo({ top: 0, behavior: "smooth" });
      }
    }, [showShareTree]);

    const isLogin = !!SessionManager.currentLoginOrNull();
    const listConnected = isLogin && index != FileManagerIndex.main && !!showConnected;
    const connectedStorages = useConnectedStorages(listConnected);

    return (
      <FmIndexContext.Provider value={index}>
        <Box sx={{ width: "100%" }}>
          <Fade in={drawerOpen || !hideWithDrawer} unmountOnExit>
            <TreeView
              selected={path ?? ""}
              defaultCollapseIcon={<ExpandMore />}
              defaultExpandIcon={<ChevronRight />}
              expanded={expanded}
              onNodeToggle={(_event, nodeIds: string[]) => {
                setExpanded(nodeIds);
              }}
            >
              <TransitionGroup>
                {showShareTree && (
                  <Collapse key={"share"}>
                    <TreeFiles level={0} path={base} elements={elements} />
                  </Collapse>
                )}
              </TransitionGroup>
              {/* Fylvo: outside the TransitionGroup, which would keep the old sidebar mounted when
                  the account's arrangement arrives. */}
              {isLogin && index == FileManagerIndex.main && sidebarItems && (
                <CustomSidebar
                  items={sidebarItems}
                  elements={elements}
                  currentFs={currentFs}
                  pathRoot={base}
                  disableSharedWithMe={disableSharedWithMe}
                  disableTrash={disableTrash}
                />
              )}
              {isLogin && !(index == FileManagerIndex.main && sidebarItems) && (
                <>
                  <TreeFiles
                    canDrop
                    level={0}
                    path={defaultPath}
                    key={defaultPath}
                    elements={currentFs == Filesystem.my ? elements : undefined}
                  />
                  {index == FileManagerIndex.main && (
                    <>
                      <TreeFiles
                        flatten
                        level={0}
                        path={"cloudreve://my/?category=image"}
                        key={"cloudreve://my/?category=image"}
                      />
                      <TreeFiles
                        flatten
                        level={0}
                        path={"cloudreve://my/?category=video"}
                        key={"cloudreve://my/?category=video"}
                      />
                      <TreeFiles
                        flatten
                        level={0}
                        path={"cloudreve://my/?category=audio"}
                        key={"cloudreve://my/?category=audio"}
                      />
                      <TreeFiles
                        flatten
                        level={0}
                        path={"cloudreve://my/?category=document"}
                        key={"cloudreve://my/?category=document"}
                      />
                    </>
                  )}
                  {!disableSharedWithMe && (
                    <TreeFiles level={0} path={defaultSharedWithMePath} key={defaultSharedWithMePath} />
                  )}
                  {/* Fylvo: the connected storages of the account, as targets of a copy or a move. */}
                  {listConnected &&
                    connectedStorages?.map((s) => {
                      const root = connectedRootUri(s.id);
                      return (
                        <TreeFiles
                          level={0}
                          path={root}
                          key={"connected" + s.id}
                          elements={base == root ? elements : undefined}
                        />
                      );
                    })}
                  {!disableTrash && (
                    <TreeFiles
                      level={0}
                      flatten
                      canDrop
                      key={defaultTrashPath}
                      path={defaultTrashPath}
                      elements={currentFs == Filesystem.trash ? elements : undefined}
                    />
                  )}
                  <Pinned />
                </>
              )}
            </TreeView>
          </Fade>
        </Box>
      </FmIndexContext.Provider>
    );
  },
);

export default TreeNavigation;
