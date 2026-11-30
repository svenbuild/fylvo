import { NotificationsNoneOutlined } from "@mui/icons-material";
import { Badge, IconButton, ListItemText, Menu, Tooltip } from "@mui/material";
import { AxiosError } from "axios";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { getInbox, InboxItem } from "../../../api/fylvo.ts";
import { AppError, Code } from "../../../api/request.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { navigateToPath, refreshFileList } from "../../../redux/thunks/filemanager.ts";
import SessionManager, { UserSettings } from "../../../session";
import TimeBadge from "../../Common/TimeBadge.tsx";
import { SquareMenuItem } from "../../FileManager/ContextMenu/ContextMenu.tsx";
import { FileManagerIndex } from "../../FileManager/FileManager.tsx";

// Fylvo: what is new for the account since it last looked here: folders shared with it, and uploads through
// its links. The bell is there only when there is something.

const pollInterval = 5 * 60 * 1000;
const minInterval = 30 * 1000;

const itemKey = (item: InboxItem) => `${item.kind}${item.id}${item.at}`;
const currentUid = () => SessionManager.currentLoginOrNull()?.user.id;

const Inbox = () => {
  const { t } = useTranslation("application");
  const dispatch = useAppDispatch();
  const path = useAppSelector((state) => state.fileManager[FileManagerIndex.main].path);
  const [fresh, setFresh] = useState<InboxItem[]>([]);
  const [seen, setSeen] = useState<InboxItem[]>([]);
  const [anchorEl, setAnchorEl] = useState<HTMLElement | null>(null);
  const seenKeys = useRef(new Set<string>());
  // The time of the last answer, to ask from there once it was looked at.
  const answeredAt = useRef<string>();

  const poll = useCallback(async () => {
    const uid = currentUid();
    if (!uid) {
      return true;
    }
    try {
      const res = await dispatch(getInbox(SessionManager.get(UserSettings.InboxSeen)));
      if (uid == currentUid()) {
        if (!SessionManager.get(UserSettings.InboxSeen)) {
          SessionManager.set(UserSettings.InboxSeen, res.now);
        }
        answeredAt.current = res.now;
        setFresh((res.items ?? []).filter((item) => !seenKeys.current.has(itemKey(item))));
      }
    } catch (e) {
      // An older server does not know it.
      return !(
        (e instanceof AppError && e.code == Code.NodeFound) ||
        (e instanceof AxiosError && e.response?.status == 404)
      );
    }
    return true;
  }, [dispatch]);

  useEffect(() => {
    let lastPoll = 0;
    let supported = true;
    const run = async () => {
      if (supported && document.visibilityState == "visible" && Date.now() - lastPoll >= minInterval) {
        lastPoll = Date.now();
        supported = await poll();
      }
    };
    run();
    const timer = setInterval(run, pollInterval);
    document.addEventListener("visibilitychange", run);
    window.addEventListener("online", run);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", run);
      window.removeEventListener("online", run);
    };
  }, [poll]);

  const open = (e: React.MouseEvent<HTMLElement>) => {
    setAnchorEl(e.currentTarget);
    fresh.forEach((item) => seenKeys.current.add(itemKey(item)));
    setSeen([...fresh, ...seen]);
    setFresh([]);
    if (answeredAt.current) {
      SessionManager.set(UserSettings.InboxSeen, answeredAt.current);
    }
  };

  const goTo = (item: InboxItem) => {
    setAnchorEl(null);
    if (path == item.uri) {
      dispatch(refreshFileList(FileManagerIndex.main));
    }
    dispatch(navigateToPath(FileManagerIndex.main, item.uri));
  };

  if (fresh.length == 0 && seen.length == 0) {
    return null;
  }

  const label = (item: InboxItem) =>
    t(`inbox.${item.kind == "share" ? "share" : item.who ? "uploadBy" : "upload"}`, {
      who: item.who,
      name: item.name,
      count: item.count,
    });

  return (
    <>
      <Tooltip title={t("inbox.title")}>
        <IconButton onClick={open} aria-label={t("inbox.title")}>
          <Badge color="primary" badgeContent={fresh.length} sx={{ "& .MuiBadge-badge": { height: 16, minWidth: 16 } }}>
            <NotificationsNoneOutlined />
          </Badge>
        </IconButton>
      </Tooltip>
      <Menu
        anchorEl={anchorEl}
        open={Boolean(anchorEl)}
        onClose={() => setAnchorEl(null)}
        slotProps={{ paper: { sx: { width: 320, maxWidth: "calc(100% - 24px)", maxHeight: "70%" } } }}
      >
        {[...fresh, ...seen].map((item) => (
          <SquareMenuItem key={itemKey(item)} onClick={() => goTo(item)}>
            <ListItemText
              primary={label(item)}
              secondary={<TimeBadge variant="caption" datetime={item.at} />}
              slotProps={{
                primary: { variant: "body2", sx: { whiteSpace: "normal", overflowWrap: "anywhere" } },
                secondary: { component: "div" },
              }}
            />
          </SquareMenuItem>
        ))}
      </Menu>
    </>
  );
};

export default Inbox;
