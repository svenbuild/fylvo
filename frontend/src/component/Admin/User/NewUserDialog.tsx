import { DialogContent, Stack, ToggleButton, ToggleButtonGroup, Typography } from "@mui/material";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { adminControlSx } from "../Common/AdminPage.tsx";
import { useNavigate } from "react-router-dom";
import { upsertUser } from "../../../api/api";
import { User, UserStatus } from "../../../api/dashboard";
import { useAppDispatch } from "../../../redux/hooks";
import { DenseFilledTextField } from "../../Common/StyledComponents";
import DraggableDialog from "../../Dialogs/DraggableDialog";
import SettingForm from "../../Pages/Setting/SettingForm";
import GroupSelectionInput from "../Common/GroupSelectionInput";
import { CopiedInvite, copyInvite } from "./inviteLink.ts";
import InviteLinkField from "./InviteLinkField.tsx";
import MustChangePasswordSwitch from "./MustChangePasswordSwitch";

export interface NewUserDialogProps {
  open: boolean;
  onClose: () => void;
  onCreated: (user: User) => void;
  // Fylvo: somebody was invited by link, the list has a new account.
  onInvited: () => void;
}

const defaultUser: User = {
  edges: {},
  id: 0,
  email: "",
  nick: "",
  password: "",
  status: UserStatus.active,
  group_users: 2,
};

const NewUserDialog = ({ open, onClose, onCreated, onInvited }: NewUserDialogProps) => {
  const { t } = useTranslation("dashboard");
  const dispatch = useAppDispatch();
  const navigate = useNavigate();
  const [loading, setLoading] = useState(false);
  const [user, setUser] = useState<User>({ ...defaultUser });
  const [mustChangePassword, setMustChangePassword] = useState(true);
  const formRef = useRef<HTMLFormElement>(null);
  // Fylvo: by default the person gets a link and sets the own password.
  const [byLink, setByLink] = useState(true);
  const [invite, setInvite] = useState<CopiedInvite | undefined>();

  useEffect(() => {
    if (open) {
      setUser({ ...defaultUser });
      setMustChangePassword(true);
      setByLink(true);
      setInvite(undefined);
    }
  }, [open]);

  const handleSubmit = () => {
    if (loading) {
      return;
    }
    if (!formRef.current?.checkValidity()) {
      formRef.current?.reportValidity();
      return;
    }

    if (byLink) {
      setLoading(true);
      dispatch(copyInvite(user.email, user.group_users))
        .then((res) => {
          setInvite(res);
          onInvited();
        })
        .catch(() => undefined)
        .finally(() => setLoading(false));
      return;
    }

    let newUser = { ...user, nick: user.email.split("@")[0] };

    setLoading(true);
    dispatch(upsertUser({ user: newUser, password: user.password, must_change_password: mustChangePassword }))
      .then((r) => {
        onCreated(r);
        onClose();
      })
      .finally(() => {
        setLoading(false);
      });
  };

  return (
    <DraggableDialog
      onAccept={handleSubmit}
      loading={loading}
      title={t("user.new")}
      showActions
      showCancel
      hideOk={!!invite}
      cancelText={invite ? t("common:close") : undefined}
      okText={byLink ? t("user.createInvite") : undefined}
      dialogProps={{
        open,
        onClose,
        fullWidth: true,
        maxWidth: "sm",
      }}
    >
      <DialogContent sx={adminControlSx}>
        <form
          ref={formRef}
          onSubmit={(e) => {
            e.preventDefault();
            if (!invite) {
              handleSubmit();
            }
          }}
        >
          {/* For the Enter key. */}
          <input type="submit" hidden />
          <Stack spacing={1.5}>
            {!invite && (
              <ToggleButtonGroup
                value={byLink ? "link" : "password"}
                exclusive
                fullWidth
                size="small"
                disabled={loading}
                onChange={(_e, mode) => mode && setByLink(mode == "link")}
              >
                <ToggleButton value="link" sx={{ textTransform: "none" }}>
                  <Typography variant="caption">{t("user.inviteByLink")}</Typography>
                </ToggleButton>
                <ToggleButton value="password" sx={{ textTransform: "none" }}>
                  <Typography variant="caption">{t("user.setPassword")}</Typography>
                </ToggleButton>
              </ToggleButtonGroup>
            )}
            <SettingForm title={t("user.email")} lgWidth={12}>
              <DenseFilledTextField
                fullWidth
                required
                type="email"
                autoFocus
                disabled={loading || !!invite}
                value={invite?.email ?? user.email}
                onChange={(e) => setUser({ ...user, email: e.target.value })}
              />
            </SettingForm>
            {invite && <InviteLinkField invite={invite} />}
            {!byLink && (
              <SettingForm title={t("user.password")} lgWidth={12}>
                <DenseFilledTextField
                  fullWidth
                  required
                  slotProps={{
                    htmlInput: {
                      minLength: 6,
                    },
                  }}
                  type="password"
                  value={user.password}
                  onChange={(e) => setUser({ ...user, password: e.target.value })}
                />
                <MustChangePasswordSwitch checked={mustChangePassword} onChange={setMustChangePassword} />
              </SettingForm>
            )}
            {!invite && (
              <SettingForm title={t("user.group")} lgWidth={12}>
                <GroupSelectionInput
                  required
                  disabled={loading}
                  value={user.group_users?.toString() ?? ""}
                  onChange={(e) => setUser({ ...user, group_users: parseInt(e) })}
                  fullWidth
                />
              </SettingForm>
            )}
          </Stack>
        </form>
      </DialogContent>
    </DraggableDialog>
  );
};

export default NewUserDialog;
