import { Stack, useMediaQuery, useTheme } from "@mui/material";
import Breadcrumb from "./Breadcrumb.tsx";
import TopActions from "./TopActions.tsx";
import { RadiusFrame } from "../../Frame/RadiusFrame.tsx";
import TopActionsSecondary from "./TopActionsSecondary.tsx";
import { SearchIndicator } from "../Search/SearchIndicator.tsx";
import ShareDownloadAll from "./ShareDownloadAll.tsx";
import { useContext } from "react";
import { useAppSelector } from "../../../redux/hooks.ts";
import { Filesystem } from "../../../util/uri.ts";
import { FmIndexContext } from "../FmIndexContext.tsx";
import { SMALL_OR_TOUCH } from "../../../fylvoTheme.ts";

const NavHeader = () => {
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("sm"));
  const fmIndex = useContext(FmIndexContext);
  const shared = useAppSelector((state) => state.fileManager[fmIndex].current_fs == Filesystem.share);
  return (
    <Stack
      direction={"row"}
      sx={{
        px: { xs: 1.5, sm: 1 },
        gap: { xs: "4px", sm: "6px" },
        minHeight: 36,
        [SMALL_OR_TOUCH]: { minHeight: 40 },
        alignItems: "center",
        flexShrink: 0,
        borderBottom: 1,
        borderColor: "divider",
        bgcolor: "background.paper",
      }}
    >
      <RadiusFrame
        sx={{
          flexGrow: 1,
          minWidth: 0,
          bgcolor: "transparent",
          overflow: "hidden",
          display: "flex",
        }}
      >
        <Breadcrumb />
        <SearchIndicator />
      </RadiusFrame>
      {shared && <ShareDownloadAll />}
      {!isMobile && (
        <TopActionsSecondary />
      )}
      <TopActions />
    </Stack>
  );
};

export default NavHeader;
