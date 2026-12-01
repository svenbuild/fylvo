import { Box, ListItemText, OutlinedSelectProps, Typography } from "@mui/material";
import { useTranslation } from "react-i18next";
import { DenseSelect } from "../../../Common/StyledComponents";
import { SquareMenuItem } from "../../../FileManager/ContextMenu/ContextMenu";

export interface BucketACLInputProps extends OutlinedSelectProps {
  value?: boolean;
  onChange: (value: boolean) => void;
}

const BucketACLInput = ({ value, onChange, ...props }: BucketACLInputProps) => {
  const { t } = useTranslation("dashboard");
  return (
    <DenseSelect
      value={value ? "1" : "0"}
      renderValue={(value) => (
        <ListItemText
          slotProps={{
            primary: { variant: "body2" },
          }}
        >
          {value === "1" ? t("policy.privateBucket") : t("policy.publicBucket")}
        </ListItemText>
      )}
      onChange={(e) => onChange(e.target.value === "1")}
      {...props}
      MenuProps={{
        PaperProps: { sx: { maxWidth: 230 } },
        MenuListProps: {
          sx: {
            "& .MuiMenuItem-root": {
              whiteSpace: "normal",
            },
          },
        },
      }}
    >
      <SquareMenuItem value={"1"}>
        <Box
          sx={{
            display: "flex",
            flexDirection: "column",
          }}
        >
          <Typography variant={"body2"} fontWeight={600}>
            {t("policy.privateBucket")}
          </Typography>
          <Typography variant={"caption"} color={"textSecondary"}>
            {t("policy.privateDes")}
          </Typography>
        </Box>
      </SquareMenuItem>
      <SquareMenuItem value={"0"}>
        <Box
          sx={{
            display: "flex",
            flexDirection: "column",
          }}
        >
          <Typography variant={"body2"} fontWeight={600}>
            {t("policy.publicBucket")}
          </Typography>
          <Typography variant={"caption"} color={"textSecondary"}>
            {t("policy.publicDes")}
          </Typography>
        </Box>
      </SquareMenuItem>
    </DenseSelect>
  );
};

export default BucketACLInput;
