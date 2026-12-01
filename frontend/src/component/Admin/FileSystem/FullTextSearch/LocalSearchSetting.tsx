import { Collapse, FormControl, FormControlLabel, ListItemText, Stack, Switch, Typography } from "@mui/material";
import { useContext } from "react";
import { useTranslation } from "react-i18next";
import { LocalSearchStatus } from "../../../../api/dashboard.ts";
import { isTrueVal } from "../../../../session/utils.ts";
import { sizeToString } from "../../../../util";
import { DenseSelect } from "../../../Common/StyledComponents.tsx";
import { SquareMenuItem } from "../../../FileManager/ContextMenu/ContextMenu.tsx";
import SettingForm from "../../../Pages/Setting/SettingForm.tsx";
import { NoMarginHelperText, SettingSection, SettingSectionContent } from "../../Settings/Settings.tsx";
import { SettingContext } from "../../Settings/SettingWrapper.tsx";

export const LocalSearchIndexType = "sqlite";

const engineName = (type: string) => {
  switch (type) {
    case LocalSearchIndexType:
      return "settings.ftsEngineBuiltIn";
    case "":
      return "settings.ftsEngineNone";
    default:
      return "settings.ftsEngineMeilisearch";
  }
};

const blockedText: Record<string, string> = {
  space: "settings.ftsBlockedSpace",
  limit: "settings.ftsBlockedLimit",
  storage: "settings.ftsBlockedStorage",
};

// Fylvo: the choice of the search engine and the switches of the one without other services.
const LocalSearchSetting = ({ status }: { status: LocalSearchStatus }) => {
  const { t } = useTranslation("dashboard");
  const { setSettings, values } = useContext(SettingContext);

  return (
    <SettingSection>
      <Typography variant="h6" gutterBottom>
        {t("settings.ftsEngine")}
      </Typography>
      <SettingSectionContent>
        <SettingForm lgWidth={5}>
          <FormControl fullWidth>
            <DenseSelect
              value={values.fts_index_type}
              onChange={(e) => setSettings({ fts_index_type: e.target.value as string })}
              inputProps={{ "aria-label": t("settings.ftsEngine") }}
            >
              {[LocalSearchIndexType, "meilisearch"].map((type) => (
                <SquareMenuItem value={type} key={type} disabled={type == LocalSearchIndexType && !status.available}>
                  <ListItemText slotProps={{ primary: { variant: "body2" } }}>{t(engineName(type))}</ListItemText>
                </SquareMenuItem>
              ))}
            </DenseSelect>
            <NoMarginHelperText>
              {t(status.available ? "settings.ftsEngineDes" : "settings.ftsEngineUnavailable")}
            </NoMarginHelperText>
            <NoMarginHelperText>{t("settings.ftsActive", { engine: t(engineName(status.active)) })}</NoMarginHelperText>
          </FormControl>
        </SettingForm>
        <Collapse in={values.fts_index_type == LocalSearchIndexType} unmountOnExit>
          <SettingForm lgWidth={5}>
            <Stack spacing={1}>
              <FormControl fullWidth>
                <FormControlLabel
                  control={
                    <Switch
                      checked={isTrueVal(values.fts_paused)}
                      onChange={(e) => setSettings({ fts_paused: e.target.checked ? "1" : "0" })}
                    />
                  }
                  label={t("settings.ftsPause")}
                />
                <NoMarginHelperText>{t("settings.ftsPauseDes")}</NoMarginHelperText>
              </FormControl>
              <Typography variant="body2" color="textSecondary">
                {t(status.running ? "settings.ftsStatusRunning" : "settings.ftsStatus", {
                  files: status.files.toLocaleString(),
                  size: sizeToString(status.size),
                })}
              </Typography>
              {blockedText[status.blocked] && (
                <Typography variant="body2" color="error">
                  {t(blockedText[status.blocked])}
                </Typography>
              )}
            </Stack>
          </SettingForm>
        </Collapse>
      </SettingSectionContent>
    </SettingSection>
  );
};

export default LocalSearchSetting;
