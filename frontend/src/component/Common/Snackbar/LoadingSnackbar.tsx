import { Box } from "@mui/material";
import MuiSnackbarContent from "@mui/material/SnackbarContent";
import { CustomContentProps, SnackbarAction } from "notistack";
import * as React from "react";
import { forwardRef } from "react";
import CircularProgress from "../CircularProgress.tsx";

declare module "notistack" {
  interface VariantOverrides {
    loading: true;
  }
}

const LoadingSnackbar = forwardRef<HTMLDivElement, CustomContentProps>((props, ref) => {
  const { message, action, id, ...other } = props;

  const resolveAction = (a: SnackbarAction): React.ReactNode => {
    if (typeof a === "function") return a(id);
    return a;
  };

  const primaryNode = resolveAction(action);

  return (
    <MuiSnackbarContent
      ref={ref}
      sx={{
        bgcolor: "background.paper",
        color: "text.primary",
        border: 1,
        borderColor: "divider",
        boxShadow: "none",
        maxWidth: 480,
        px: "10px",
        py: 0,
        "& .MuiSnackbarContent-message": { width: "100%", py: "6px" },
      }}
      message={
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            flexWrap: "wrap",
            width: "100%",
          }}
        >
          <Box>
            <CircularProgress
              size={16}
              sx={{ height: 16, mr: 1 }}
            />
          </Box>
          <Box sx={{ flex: 1 }}>{message}</Box>
          {primaryNode && (
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                marginLeft: "auto",
                paddingLeft: "16px",
                marginRight: "-8px",
              }}
            >
              {primaryNode}
            </Box>
          )}
        </Box>
      }
    />
  );
});

export default LoadingSnackbar;
