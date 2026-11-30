import { Box, Button, List, ListItem, Stack, Tooltip, Typography } from "@mui/material";
import { useTranslation } from "react-i18next";
import { sendDeleteShare } from "../../../../api/api.ts";
import { Share } from "../../../../api/explorer.ts";
import { useAppDispatch } from "../../../../redux/hooks.ts";
import { confirmOperation } from "../../../../redux/thunks/dialog.ts";
import { copyToClipboard } from "../../../../util";
import { NoWrapTypography } from "../../../Common/StyledComponents.tsx";
import TimeBadge from "../../../Common/TimeBadge.tsx";
import { ShareExpires } from "../../TopBar/ShareInfoPopover.tsx";
import { ShareMembersBadge } from "./ShareMembers.tsx";
import ShareUploadBadge from "./ShareUploadBadge.tsx";

export interface ExistingSharesProps {
  shares: Share[];
  disabled?: boolean;
  onEdit: (share: Share) => void;
  onStopped: (share: Share) => void;
}

// Fylvo: how a file or folder is shared already, each with what can be done right away.
const ExistingShares = ({ shares, disabled, onEdit, onStopped }: ExistingSharesProps) => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();

  const stop = async (share: Share) => {
    try {
      await dispatch(confirmOperation(t("application:fileManager.deleteShareWarning")));
      await dispatch(sendDeleteShare(share.id));
      onStopped(share);
    } catch (e) {
      // Not confirmed, or told by the request.
    }
  };

  return (
    <List disablePadding>
      {shares.map((share) => (
        <ListItem
          key={share.id}
          disableGutters
          sx={{ display: "block", py: 1, borderTop: 1, borderColor: "divider", "&:first-of-type": { borderTop: 0 } }}
        >
          <Tooltip title={share.member_only ? "" : share.url}>
            <NoWrapTypography variant="body2" color={share.expired ? "text.disabled" : undefined}>
              {share.member_only ? t("application:modals.sharedWithPeopleTitle") : share.url}
            </NoWrapTypography>
          </Tooltip>
          <Box sx={{ display: "flex", alignItems: "center", gap: 1, flexWrap: "wrap" }}>
            <Typography variant="caption" color="text.secondary">
              {share.expired ? (
                t("application:share.expired")
              ) : share.expires || share.remain_downloads != undefined ? (
                <ShareExpires expires={share.expires} remain_downloads={share.remain_downloads} />
              ) : (
                <TimeBadge variant="inherit" datetime={share.created_at ?? ""} />
              )}
            </Typography>
            {share.member_only && <ShareMembersBadge share={share} />}
            {share.allow_upload && <ShareUploadBadge share={share} />}
          </Box>
          <Stack direction="row" spacing={1} sx={{ mt: 0.5 }}>
            {!share.member_only && !share.expired && (
              <Button size="small" variant="contained" disabled={disabled} onClick={() => copyToClipboard(share.url)}>
                {t("common:copyToClipboard")}
              </Button>
            )}
            <Button size="small" color="inherit" disabled={disabled} onClick={() => onEdit(share)}>
              {t(`application:fileManager.${share.expired ? "editAndReactivate" : "edit"}`)}
            </Button>
            <Button size="small" color="error" disabled={disabled} onClick={() => stop(share)}>
              {t("application:modals.stopSharing")}
            </Button>
          </Stack>
        </ListItem>
      ))}
    </List>
  );
};

export default ExistingShares;
