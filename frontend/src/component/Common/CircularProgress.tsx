import { Box, CircularProgress, circularProgressClasses, CircularProgressProps, keyframes } from "@mui/material";
import { forwardRef } from "react";

export interface FacebookCircularProgressProps extends CircularProgressProps {
  bgColor?: string;
  fgColor?: string;
}

// Not shown for what loads in a moment.
export const lateSpinner = {
  animation: `${keyframes({ from: { opacity: 0 }, to: { opacity: 1 } })} 150ms 200ms backwards`,
};

const FacebookCircularProgress = forwardRef(({ sx, bgColor, fgColor, ...rest }: FacebookCircularProgressProps, ref) => {
  return (
    <Box sx={{ position: "relative", ...sx }} ref={ref}>
      <CircularProgress
        variant="determinate"
        sx={{
          color: (theme) => bgColor ?? theme.palette.divider,
        }}
        size={24}
        thickness={3}
        {...rest}
        value={100}
      />
      <CircularProgress
        sx={{
          color: (theme) => fgColor ?? theme.palette.primary.main,
          position: "absolute",
          left: 0,
          [`& .${circularProgressClasses.circle}`]: {
            strokeLinecap: "round",
          },
        }}
        size={24}
        thickness={3}
        {...rest}
      />
    </Box>
  );
});

export default FacebookCircularProgress;
