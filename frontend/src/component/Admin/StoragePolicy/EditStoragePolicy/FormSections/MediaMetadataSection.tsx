import { FormControl, FormControlLabel, Link, Switch, Typography } from "@mui/material";
import { useCallback, useContext } from "react";
import { Trans, useTranslation } from "react-i18next";
import { Link as RouterLink } from "react-router-dom";
import { StoragePolicy } from "../../../../../api/dashboard";
import { PolicyType } from "../../../../../api/explorer";
import SettingForm from "../../../../Pages/Setting/SettingForm";
import { NoMarginHelperText, SettingSection, SettingSectionContent } from "../../../Settings/Settings";
import { StoragePolicySettingContext } from "../StoragePolicySettingWrapper";

const MediaMetadataSection = () => {
  const { t } = useTranslation("dashboard");
  const { values, setPolicy } = useContext(StoragePolicySettingContext);

  const onMediaMetaGeneratorProxyChange = useCallback(
    (e: React.ChangeEvent<HTMLInputElement>) => {
      setPolicy((p: StoragePolicy) => ({
        ...p,
        settings: { ...p.settings, media_meta_generator_proxy: e.target.checked ? true : undefined },
      }));
    },
    [setPolicy],
  );

  if (values.type === PolicyType.local) {
    return null;
  }

  return (
    <SettingSection>
      <Typography variant="h6" gutterBottom>
        {t("settings.extractMediaMeta")}
      </Typography>
      <SettingSectionContent>
        <SettingForm lgWidth={5}>
          <FormControl fullWidth>
            <FormControlLabel
              control={
                <Switch
                  checked={values.settings?.media_meta_generator_proxy ?? false}
                  onChange={onMediaMetaGeneratorProxyChange}
                />
              }
              label={t("policy.mediaExtractorProxy")}
            />
            <NoMarginHelperText>
              <Trans
                i18nKey="policy.mediaExtractorProxyDes"
                ns="dashboard"
                components={[<Link component={RouterLink} to="/admin/settings?tab=mediaProcessing" />]}
              />
            </NoMarginHelperText>
          </FormControl>
        </SettingForm>
      </SettingSectionContent>
    </SettingSection>
  );
};

export default MediaMetadataSection;
