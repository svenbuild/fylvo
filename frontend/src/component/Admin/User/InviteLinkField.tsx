import { IconButton, Typography } from "@mui/material";
import dayjs from "dayjs";
import { useTranslation } from "react-i18next";
import { copyToClipboard } from "../../../util";
import { formatLocalTime } from "../../../util/datetime.ts";
import { DenseFilledTextField } from "../../Common/StyledComponents";
import CopyOutlined from "../../Icons/CopyOutlined.tsx";
import SettingForm from "../../Pages/Setting/SettingForm";
import { CopiedInvite } from "./inviteLink.ts";

const InviteLinkField = ({ invite, noContainer }: { invite: CopiedInvite; noContainer?: boolean }) => {
  const { t } = useTranslation("dashboard");
  return (
    <SettingForm
      title={`${t(invite.created ? "user.inviteLink" : "user.signInLink")}: ${invite.email}`}
      lgWidth={12}
      noContainer={noContainer}
    >
      <DenseFilledTextField
        fullWidth
        value={invite.url}
        onFocus={(e) => e.target.select()}
        slotProps={{
          htmlInput: { readOnly: true },
          input: {
            endAdornment: (
              <IconButton
                size="small"
                aria-label={t("common:copyToClipboard")}
                onClick={() => copyToClipboard(invite.url)}
              >
                <CopyOutlined fontSize="small" />
              </IconButton>
            ),
          },
        }}
      />
      <Typography variant="caption" color="text.secondary" component="div">
        {t(invite.created ? "user.inviteLinkDes" : "user.signInLinkDes")} {formatLocalTime(dayjs(invite.expires))}
      </Typography>
    </SettingForm>
  );
};

export default InviteLinkField;
