import { ArrowBackIos } from "@mui/icons-material";
import { LoadingButton } from "@mui/lab";
import { Box, Button, FormControl, Link, Typography } from "@mui/material";
import { useSnackbar } from "notistack";
import { FormEvent, useRef, useState } from "react";
import { Trans, useTranslation } from "react-i18next";
import { Link as RouterLink, useNavigate } from "react-router-dom";
import { send2FALogin, sendReset } from "../../../api/api.ts";
import { useAppDispatch } from "../../../redux/hooks.ts";
import { refreshUserSession } from "../../../redux/thunks/session.ts";
import PageTitle from "../../../router/PageTitle.tsx";
import { useQuery } from "../../../util";
import { OutlineIconTextField } from "../../Common/Form/OutlineIconTextField.tsx";
import { DefaultCloseAction } from "../../Common/Snackbar/snackbar.tsx";
import Password from "../../Icons/Password.tsx";
import Phase2FA from "./Phases/Phase2FA.tsx";

const Reset = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { enqueueSnackbar } = useSnackbar();
  const dispatch = useAppDispatch();
  const query = useQuery();

  const formRef = useRef<HTMLFormElement>(null);
  const [password, setPassword] = useState("");
  const [passwordRepeat, setPasswordRepeat] = useState("");
  const [loading, setLoading] = useState(false);
  const [twoFaSession, setTwoFaSession] = useState("");
  const [otp, setOtp] = useState("");

  const submit = () => {
    if (!formRef.current) {
      return;
    }

    if (!formRef.current.checkValidity()) {
      formRef.current.reportValidity();
      return;
    }

    if (passwordRepeat != password) {
      enqueueSnackbar({
        message: t("login.passwordNotMatch"),
        variant: "warning",
        action: DefaultCloseAction,
      });
      return;
    }

    setLoading(true);
    dispatch(
      sendReset(query.get("id") ?? "0", {
        password,
        secret: query.get("secret") ?? "",
      }),
    )
      .then((u) => {
        // Fylvo: signed in right away, or after the second factor; an older server asks for the sign-in.
        if (u?.user && u.token) {
          dispatch(refreshUserSession({ user: u.user, token: u.token }, null, t("login.passwordReset")));
          return;
        }
        if (u?.two_fa_session) {
          setTwoFaSession(u.two_fa_session);
        } else {
          navigate("/session?phase=email&email=" + encodeURIComponent(u?.email ?? ""));
        }
        enqueueSnackbar({
          message: t("login.passwordReset"),
          variant: "success",
          action: DefaultCloseAction,
        });
      })
      .finally(() => {
        setLoading(false);
      });
  };

  const finish2FA = (code: string) => {
    setLoading(true);
    dispatch(send2FALogin({ otp: code, session_id: twoFaSession }))
      .then((res) => dispatch(refreshUserSession(res, null)))
      .catch(() => setOtp(""))
      .finally(() => setLoading(false));
  };

  if (twoFaSession) {
    return (
      <Box sx={{ overflow: "hidden" }}>
        <PageTitle title={t("login.2FA")} />
        <Typography variant={"h6"}>{t("login.2FA")}</Typography>
        <Box
          component={"form"}
          sx={{ mt: 1 }}
          onSubmit={(e: FormEvent) => {
            e.preventDefault();
            finish2FA(otp);
          }}
        >
          <Phase2FA
            loading={loading}
            otp={otp}
            onOtpChange={(code) => {
              setOtp(code);
              if (code.length == 6) {
                finish2FA(code);
              }
            }}
            control={{
              submit: (
                <LoadingButton sx={{ mt: 2 }} type="submit" fullWidth variant="contained" loading={loading}>
                  <span>{t("login.signIn")}</span>
                </LoadingButton>
              ),
              back: (
                <Button startIcon={<ArrowBackIos />} size={"small"} sx={{ mt: 2 }} onClick={() => navigate("/session")}>
                  {t("login.back")}
                </Button>
              ),
            }}
          />
        </Box>
      </Box>
    );
  }

  return (
    <Box>
      <PageTitle title={t("login.resetPassword")} />
      <Box sx={{ overflow: "hidden" }}>
        <Typography variant={"h6"}>{t("login.resetPassword")}</Typography>
        <Box component={"form"} sx={{ mt: 1 }} ref={formRef}>
          <Box>
            <FormControl variant="standard" margin="normal" required fullWidth>
              <OutlineIconTextField
                autoFocus={true}
                variant={"outlined"}
                label={t("login.password")}
                inputProps={{
                  name: "password",
                  type: "password",
                  id: "password",
                  required: "true",
                  minLength: 6,
                }}
                onChange={(e) => setPassword(e.target.value)}
                icon={<Password />}
                value={password}
                autoComplete={"new-password"}
              />
            </FormControl>
            <FormControl variant="standard" margin="normal" required fullWidth>
              <OutlineIconTextField
                autoFocus={true}
                variant={"outlined"}
                label={t("login.repeatPassword")}
                inputProps={{
                  name: "password",
                  type: "password",
                  id: "password",
                  required: "true",
                  minLength: 6,
                }}
                onChange={(e) => setPasswordRepeat(e.target.value)}
                icon={<Password />}
                value={passwordRepeat}
                autoComplete={"new-password"}
              />
            </FormControl>
            <LoadingButton
              sx={{ mt: 2 }}
              onClick={submit}
              fullWidth
              variant="contained"
              color="primary"
              loading={loading}
            >
              <span>{t("login.resetPassword")}</span>
            </LoadingButton>
            <Box sx={{ mt: 2, typography: "body2", textAlign: "center" }}>
              <Trans
                ns={"application"}
                i18nKey={"login.haveAccountSignInNow"}
                components={[<Link underline="hover" component={RouterLink} to="/session" />]}
              />
            </Box>
          </Box>
        </Box>
      </Box>
    </Box>
  );
};

export default Reset;
