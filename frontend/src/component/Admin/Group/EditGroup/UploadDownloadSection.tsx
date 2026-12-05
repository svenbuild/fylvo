import { FormControl, FormControlLabel, Switch, Typography } from "@mui/material";
import { useCallback, useContext, useMemo } from "react";
import { useTranslation } from "react-i18next";
import { GroupEnt } from "../../../../api/dashboard";
import { GroupPermission } from "../../../../api/user";
import Boolset from "../../../../util/boolset";
import SizeInput from "../../../Common/SizeInput";
import SettingForm from "../../../Pages/Setting/SettingForm";
import { NoMarginHelperText, SettingSection, SettingSectionContent } from "../../Settings/Settings";
import { GroupSettingContext } from "./GroupSettingWrapper";

const UploadDownloadSection = () => {
  const { t } = useTranslation("dashboard");
  const { values, setGroup } = useContext(GroupSettingContext);

  const permission = useMemo(() => {
    return new Boolset(values.permissions ?? "");
  }, [values.permissions]);

  const onAllowArchiveDownloadChange = useCallback(
    (e: React.ChangeEvent<HTMLInputElement>) => {
      setGroup((p: GroupEnt) => ({
        ...p,
        permissions: new Boolset(p.permissions).set(GroupPermission.archive_download, e.target.checked).toString(),
      }));
    },
    [setGroup],
  );

  const onDownloadSpeedLimitChange = useCallback(
    (e: number) => {
      setGroup((p: GroupEnt) => ({ ...p, speed_limit: e ? e : undefined }));
    },
    [setGroup],
  );

  return (
    <SettingSection>
      <Typography variant="h6" gutterBottom>
        {t("group.uploadDownload")}
      </Typography>
      <SettingSectionContent>
        <SettingForm lgWidth={5}>
          <FormControl fullWidth>
            <FormControlLabel
              control={
                <Switch
                  checked={permission.enabled(GroupPermission.archive_download)}
                  onChange={onAllowArchiveDownloadChange}
                />
              }
              label={t("group.serverSideBatchDownload")}
            />
            <NoMarginHelperText>{t("group.serverSideBatchDownloadDes")}</NoMarginHelperText>
          </FormControl>
        </SettingForm>
        <SettingForm lgWidth={5} title={t("group.downloadSpeedLimit")}>
          <FormControl fullWidth>
            <SizeInput
              suffix={"/s"}
              variant={"outlined"}
              value={values?.speed_limit ?? 0}
              onChange={onDownloadSpeedLimitChange}
            />
            <NoMarginHelperText>{t("group.downloadSpeedLimitDes")}</NoMarginHelperText>
          </FormControl>
        </SettingForm>
      </SettingSectionContent>
    </SettingSection>
  );
};

export default UploadDownloadSection;
