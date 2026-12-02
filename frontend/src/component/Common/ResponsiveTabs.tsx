import * as React from "react";
import { Box } from "@mui/material";
import { StyledTab, StyledTabs } from "./StyledComponents.tsx";

export interface Tab<T> {
  label: React.ReactNode;
  value: T;
  icon?: React.ReactElement;
}

export interface ResponsiveTabsProps<T> {
  tabs: Tab<T>[];
  value: T;
  onChange: (event: React.SyntheticEvent, value: T) => void;
}

// Fylvo: all tabs stay visible. Without room they scroll sideways (swipe, touchpad, Shift+wheel)
// instead of hiding behind a "Show more" menu.
const ResponsiveTabs = <T,>({ tabs, value, onChange }: ResponsiveTabsProps<T>) => (
  <Box
    sx={{
      borderBottom: 1,
      borderColor: "divider",
      pb: "2px",
    }}
  >
    <StyledTabs
      value={value}
      onChange={onChange}
      variant="scrollable"
      scrollButtons={false}
      sx={{
        "& .MuiTabs-scroller": {
          overflowX: "auto!important",
          overflowY: "hidden",
          scrollbarWidth: "none",
          "&::-webkit-scrollbar": { display: "none" },
        },
      }}
    >
      {tabs.map((tab) => (
        <StyledTab key={String(tab.value)} label={tab.label} value={tab.value} icon={tab.icon} />
      ))}
    </StyledTabs>
  </Box>
);

export default ResponsiveTabs;
