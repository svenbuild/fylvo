import React from "react";
import { Box, Fade, Typography } from "@mui/material";
import { useTranslation } from "react-i18next";
import CloudArrowIUp from "../Icons/CloudArrowIUp.tsx";

export function DropFileBackground({ open }: { open: boolean }) {
  const { t } = useTranslation();
  return (
    // Fylvo: the folders below stay visible and reachable, so files can be dropped on one of them.
    <Fade in={open} unmountOnExit>
      <Box
        sx={{
          position: "fixed",
          bottom: 24,
          left: "50%",
          transform: "translateX(-50%)",
          zIndex: (theme) => theme.zIndex.modal + 1,
          pointerEvents: "none",
          color: "text.primary",
          display: "flex",
          alignItems: "center",
          gap: 1,
          px: "16px",
          py: "12px",
          bgcolor: "background.paper",
          border: 1,
          borderColor: "divider",
          borderRadius: 1,
        }}
      >
        <CloudArrowIUp color="action" />
        <Typography variant="subtitle2">{t("uploader.dropFileHere")}</Typography>
      </Box>
    </Fade>
  );
}
