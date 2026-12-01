import { Alert, Box, Button, CircularProgress, Container, FormControlLabel, InputAdornment, Radio, RadioGroup, Snackbar, Typography } from "@mui/material";
import { homeDir, join } from "@tauri-apps/api/path";
import { platform } from "@tauri-apps/plugin-os";
import { openUrl, openPath } from "@tauri-apps/plugin-opener";
import { open as openDialog } from "@tauri-apps/plugin-dialog";
import { invoke } from '@tauri-apps/api/core';
import confetti from "canvas-confetti";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useParams } from "react-router-dom";
import defaultLogo from "../assets/fylvo.svg";
import { FilledTextField } from "../common/StyledComponent";
import { useIsWindows10 } from "../hooks/useIsWindows10";
import { fetchSiteIcon, isValidUrl } from "../utils/manifest";
import { generatePKCEPair, randomCryptoString } from "../utils/pkce";
import {
  exchangeTokens,
  isValidationError,
  validateSiteVersion,
  type TokenResponse,
} from "../utils/siteValidation";
import { listen } from '@tauri-apps/api/event';
import { getCurrentWindow } from '@tauri-apps/api/window';
import { CALLBACK_PATH, CLIENT_ID, SCOPES } from "../utils/constants";

type PageState = "url_input" | "waiting" | "final_setup" | "setting_up" | "success";

// Fylvo: on Linux a drive can be a virtual drive (files loaded when opened), the default there.
const isLinux = platform() === "linux";
type DriveMode = "drive" | "sync";

function normalizeSiteUrl(value: string) {
  const trimmed = value.trim();
  return !trimmed || trimmed.includes("://") ? trimmed : `https://${trimmed}`;
}

/** The first free `~/Fylvo`, `~/Fylvo 2`, ... (not a drive yet, empty or not there yet). */
async function suggestedDriveFolder(): Promise<string> {
  const home = await homeDir();
  const used = new Set(
    (await invoke<{ sync_path: string }[]>("get_drives_info").catch(() => [])).map((d) => d.sync_path),
  );
  for (let i = 1; i <= 20; i++) {
    const path = await join(home, i === 1 ? "Fylvo" : `Fylvo ${i}`);
    if (!used.has(path) && (await invoke<boolean>("is_dir_empty", { path }))) {
      return path;
    }
  }
  return "";
}

interface OAuthCallbackData {
  code: string;
  state: string;
  name: string;
  path: string;
  user_id?: string;
}

// Store PKCE data for use after OAuth redirect
export interface PKCESession {
  codeVerifier: string;
  codeChallenge: string;
  siteUrl: string;
  siteVersion: string;
  siteIcon?: string;
  state?: string;
  callbackData?: OAuthCallbackData;
  // The code can be exchanged once; kept for another try with another folder.
  tokens?: TokenResponse;
}

interface AddDriveProps {
  mode?: "add" | "reauthorize";
  restart: () => void;
}

function parseDeeplinkUrl(url: string): OAuthCallbackData | null {
  try {
    // Handle custom protocol: fylvo://mount?code=xxx&state=xxx
    const urlObj = new URL(url);
    const code = urlObj.searchParams.get("code");
    const state = urlObj.searchParams.get("state");
    const name = urlObj.searchParams.get("name") || "";
    const path = urlObj.searchParams.get("path") || "";
    const user_id = urlObj.searchParams.get("user_id") || "";
    if (code && state) {
      return { code, state, name, path, user_id };
    }
    return null;
  } catch {
    return null;
  }
}

function buildAuthorizeUrl(siteUrl: string, codeChallenge: string, state: string): string {
  const url = new URL("/session/authorize", siteUrl);
  const params = {
    response_type: "code",
    client_id: CLIENT_ID,
    scope: SCOPES,
    redirect_uri: CALLBACK_PATH,
    code_challenge: codeChallenge,
    code_challenge_method: "S256",
    state: state,
  };
  // Use encodeURIComponent to encode spaces as %20 instead of +
  url.search = Object.entries(params)
    .map(([key, value]) => `${encodeURIComponent(key)}=${encodeURIComponent(value)}`)
    .join("&");
  return url.toString();
}

export default function AddDrivePage({ mode }: Pick<AddDriveProps, "mode">) {
  const [round, setRound] = useState(0);
  return <AddDrive key={round} mode={mode} restart={() => setRound((n) => n + 1)} />;
}

function AddDrive({ mode = "add", restart }: AddDriveProps) {
  const { t } = useTranslation();
  const { driveId, siteUrl: encodedSiteUrl, driveName: driveNameQuery } = useParams<{ driveId?: string; siteUrl?: string, driveName: string }>();
  const isReauthorize = mode === "reauthorize" && driveId && encodedSiteUrl;
  const decodedSiteUrl = encodedSiteUrl ? decodeURIComponent(encodedSiteUrl) : "";
  // Only Windows 11 draws its Mica backdrop behind the page.
  const isWindows = platform() === "windows";
  const solidPage = useIsWindows10() || !isWindows;

  const [siteUrl, setSiteUrl] = useState(isReauthorize ? decodedSiteUrl : "");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [snackbarOpen, setSnackbarOpen] = useState(false);
  const [logo, setLogo] = useState(defaultLogo);
  const [authorizeUrl, setAuthorizeUrl] = useState<string | null>(null);
  const [pageState, setPageState] = useState<PageState>("url_input");
  const [finishSignIn, setFinishSignIn] = useState(false);
  const [localPath, setLocalPath] = useState("");
  const [folderNotEmpty, setFolderNotEmpty] = useState(false);
  const [driveMode, setDriveMode] = useState<DriveMode>(isLinux ? "drive" : "sync");
  const [driveName, setDriveName] = useState(driveNameQuery ? decodeURIComponent(driveNameQuery) : "");
  const lastFetchedUrl = useRef<string>("");
  const currentIconUrl = useRef<string | undefined>(undefined);
  const pkceSessionRef = useRef<PKCESession | null>(null);
  const hasInitialized = useRef(false);

  // Listen for deeplink events from OAuth callback
  useEffect(() => {
    let unlisten: () => void;
    listen<string>('deeplink', (event) => {
      console.log("Received deeplink event:", event.payload);

      const callbackData = parseDeeplinkUrl(event.payload);
      if (!callbackData) {
        console.error("Failed to parse deeplink URL:", event.payload);
        return;
      }

      // Verify state matches current session
      if (!pkceSessionRef.current || callbackData.state !== pkceSessionRef.current.state) {
        console.error("State mismatch or no active session", pkceSessionRef.current, callbackData);
        setError(t("addDrive.errors.stateMismatch"));
        setSnackbarOpen(true);
        return;
      }

      if (pkceSessionRef.current.callbackData?.code === callbackData.code) return;
      pkceSessionRef.current.tokens = undefined;
      pkceSessionRef.current.callbackData = callbackData;
      if (isReauthorize) {
        setFinishSignIn(true);
        return;
      }

      if (callbackData.name) setDriveName(callbackData.name);
      suggestedDriveFolder().then((path) => {
        setLocalPath((current) => current || path);
      }).catch(() => {});
      setPageState("final_setup");
    }).then((fn) => {
      unlisten = fn;
    });

    return () => {
      if (unlisten) {
        unlisten();
      }
    };
  }, [t, isReauthorize]);

  // Asked for again while it is open: what is done gives way to the new page, and an unfinished
  // page of another drive as well, unless a folder is being chosen there.
  useEffect(() => {
    const unlisten = listen<string>("drive-window", ({ payload }) => {
      const page = payload.slice(payload.indexOf("#"));
      const other = page.split("?")[0] !== window.location.hash.split("?")[0];
      const busy = pageState === "final_setup" || pageState === "setting_up";
      if (pageState === "success" || (other && !busy)) {
        window.location.hash = page;
        restart();
      }
    });
    return () => void unlisten.then((stop) => stop());
  }, [pageState, restart]);

  // Fetch site icon when URL changes and is valid
  const handleUrlBlur = () => {
    const trimmedUrl = normalizeSiteUrl(siteUrl);
    setSiteUrl(trimmedUrl);
    if (!isValidUrl(trimmedUrl) || trimmedUrl === lastFetchedUrl.current) {
      return;
    }

    lastFetchedUrl.current = trimmedUrl;

    fetchSiteIcon(trimmedUrl)
      .then((iconUrl) => {
        if (iconUrl) {
          // Preload the image to ensure it loads successfully
          const img = new Image();
          img.onload = () => {
            setLogo(iconUrl);
            currentIconUrl.current = iconUrl;
          };
          img.onerror = () => {
            console.error("Failed to load site icon:", iconUrl);
            currentIconUrl.current = undefined;
          };
          img.src = iconUrl;
        }
      })
      .catch((err) => {
        console.error("Failed to fetch manifest:", err);
        currentIconUrl.current = undefined;
      });
  };

  // Reset logo when URL is cleared or becomes invalid
  useEffect(() => {
    if (!siteUrl.trim() || !isValidUrl(normalizeSiteUrl(siteUrl))) {
      setLogo(defaultLogo);
      lastFetchedUrl.current = "";
      currentIconUrl.current = undefined;
    }
  }, [siteUrl]);

  // Shared authorization logic
  const startAuthorization = useCallback(async (urlToAuthorize: string) => {
    setLoading(true);
    setSnackbarOpen(false);

    try {
      // Validate site version first
      const version = await validateSiteVersion(urlToAuthorize);
      console.log("Site version:", version);

      // Generate PKCE pair
      const { codeVerifier, codeChallenge } = await generatePKCEPair();
      // Add "reauthorize:" prefix to state when in reauthorize mode
      const stateValue = isReauthorize
        ? `reauthorize:${randomCryptoString(32)}`
        : randomCryptoString(32);

      // Store PKCE session data for use after OAuth redirect
      pkceSessionRef.current = {
        codeVerifier,
        codeChallenge,
        siteUrl: urlToAuthorize.trim(),
        siteVersion: version,
        siteIcon: currentIconUrl.current,
        state: stateValue,
      };

      // Build and open the authorization URL
      const authUrl = buildAuthorizeUrl(urlToAuthorize.trim(), codeChallenge, stateValue);
      setAuthorizeUrl(authUrl);
      setPageState("waiting");
      await openUrl(authUrl);
    } catch (error) {
      if (isValidationError(error)) {
        setError(t(`addDrive.errors.${error.type}`, error.params));
      } else {
        const message = error instanceof Error ? error.message : String(error);
        setError(t("addDrive.errors.connectionFailed", { message }));
      }
      setSnackbarOpen(true);
    } finally {
      setLoading(false);
    }
  }, [t, isReauthorize]);

  // Auto-start authorization flow when in reauthorize mode
  useEffect(() => {
    if (isReauthorize && !hasInitialized.current) {
      hasInitialized.current = true;
      // Fetch site icon for the reauthorize URL
      fetchSiteIcon(decodedSiteUrl)
        .then((iconUrl) => {
          if (iconUrl) {
            const img = new Image();
            img.onload = () => {
              setLogo(iconUrl);
              currentIconUrl.current = iconUrl;
            };
            img.src = iconUrl;
          }
        })
        .catch((err) => {
          console.error("Failed to fetch manifest:", err);
        });

      // Auto-start the authorization flow
      startAuthorization(decodedSiteUrl);
    }
  }, [isReauthorize, decodedSiteUrl, startAuthorization]);

  // Trigger confetti effect when entering success state
  useEffect(() => {
    if (pageState === "success") {
      confetti({
        particleCount: 100,
        spread: 70,
        origin: { y: 0.6 },
      });
    }
  }, [pageState]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    await startAuthorization(normalizeSiteUrl(siteUrl));
  };

  const handleOpenAuthorizeUrl = async () => {
    if (authorizeUrl) {
      await openUrl(authorizeUrl);
    }
  };

  const [linkCopied, setLinkCopied] = useState(false);
  const handleCopyAuthorizeUrl = async () => {
    if (!authorizeUrl) return;
    try {
      await navigator.clipboard.writeText(authorizeUrl);
      setLinkCopied(true);
      setTimeout(() => setLinkCopied(false), 3000);
    } catch (error) {
      console.error("Failed to copy the sign-in link:", error);
    }
  };

  const handleBack = () => {
    setAuthorizeUrl(null);
    setPageState("url_input");
    setLocalPath("");
    setFolderNotEmpty(false);
    pkceSessionRef.current = null;
  };

  const handleCloseSnackbar = () => {
    setSnackbarOpen(false);
  };

  const checkDirEmpty = async (path: string) => {
    try {
      const empty = await invoke<boolean>('is_dir_empty', { path });
      setFolderNotEmpty(!empty);
    } catch {
      setFolderNotEmpty(false);
    }
  };

  const handleBrowseFolder = async () => {
    const selected = await openDialog({
      directory: true,
      multiple: false,
      title: t("addDrive.selectFolder"),
    });
    if (selected) {
      setLocalPath(selected);
      await checkDirEmpty(selected);
    }
  };

  const finishDrive = useCallback(async () => {
    setPageState("setting_up");

    let tokens: TokenResponse;
    try {
      tokens = pkceSessionRef.current!.tokens ?? await exchangeTokens(
        pkceSessionRef.current!.siteUrl,
        pkceSessionRef.current!.callbackData!.code,
        pkceSessionRef.current!.codeVerifier
      );
      pkceSessionRef.current!.tokens = tokens;
    } catch (error) {
      if (isValidationError(error)) {
        setError(t(`addDrive.errors.${error.type}`, error.params));
      } else {
        const message = error instanceof Error ? error.message : String(error);
        setError(t("addDrive.errors.connectionFailed", { message }));
      }
      setPageState(isReauthorize ? "waiting" : "final_setup");
      setSnackbarOpen(true);
      return;
    }

    // Clean the site URL to only include origin (no path or trailing slash)
    const cleanSiteUrl = new URL(pkceSessionRef.current!.siteUrl).origin;

    try {
      await invoke('add_drive', {
        config: {
          site_url: cleanSiteUrl,
          access_token: tokens.access_token,
          refresh_token: tokens.refresh_token,
          access_token_expires: tokens.expires_in,
          refresh_token_expires: tokens.refresh_token_expires_in,
          drive_name: driveName,
          local_path: localPath,
          remote_path: pkceSessionRef.current!.callbackData!.path,
          user_id: pkceSessionRef.current!.callbackData!.user_id || "",
          drive_id: isReauthorize ? driveId : undefined,
          mode: isLinux ? driveMode : undefined,
        }
      });
      if (isReauthorize) {
        await getCurrentWindow().close();
      } else {
        setPageState("success");
      }
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      setError(t("addDrive.errors.addDriveFailed", { message }));
      setPageState(isReauthorize ? "waiting" : "final_setup");
      setSnackbarOpen(true);
    }
  }, [driveId, driveMode, driveName, isReauthorize, localPath, t]);

  useEffect(() => {
    if (!finishSignIn) return;
    setFinishSignIn(false);
    void finishDrive();
  }, [finishSignIn, finishDrive]);

  const handleFinish = (event: React.FormEvent) => {
    event.preventDefault();
    void finishDrive();
  };

  const handleOpenDriveAndClose = async () => {
    const pathToOpen = localPath.endsWith('/') || localPath.endsWith('\\') ? localPath : localPath + '/';
    await openPath(pathToOpen);
    await getCurrentWindow().close();
  }

  return (
    <Container maxWidth="sm" sx={{ backgroundColor: solidPage ? "background.default" : undefined, minHeight: "100vh" }}>
      <Box
        sx={{
          minHeight: "100vh",
          display: "flex",
          flexDirection: "column",
          justifyContent: "center",
          alignItems: "center",
          py: 4,
        }}
      >
        <Box
          sx={{
            p: 4,
            py: 2,
            width: "100%",
            display: "flex",
            flexDirection: "column",
            alignItems: "center",
            gap: 1,
            borderRadius: 3,
          }}
        >
          {pageState !== "setting_up" && pageState !== "success" && <Box
            component="img"
            src={logo}
            alt="Fylvo"
            sx={{
              width: 120,
              height: "auto",
              mb: 2,
            }}
          />}

          {pageState === "success" ? (
            // Success state - all done!
            <>
              <Typography
                variant="h1"
                sx={{ fontSize: 64, mt: 2 }}
              >
                🎉
              </Typography>
              <Typography
                sx={{ mt: 2 }}
                variant="h5"
                component="h1"
                fontWeight={500}
                textAlign="center"
              >
                {isReauthorize ? t("addDrive.reauthorizeSuccessTitle") : t("addDrive.successTitle")}
              </Typography>

              <Box
                sx={{
                  width: "100%",
                  display: "flex",
                  flexDirection: "column",
                  gap: 2,
                  mt: 2,
                }}
              >
                {isReauthorize ? (
                  <Button
                    variant="contained"
                    size="large"
                    fullWidth
                    onClick={() => getCurrentWindow().close()}
                  >
                    {t("addDrive.close")}
                  </Button>
                ) : (
                  <Button
                    variant="contained"
                    size="large"
                    fullWidth
                    onClick={handleOpenDriveAndClose}
                  >
                    {t("addDrive.openDrive", { name: driveName })}
                  </Button>
                )}
              </Box>
            </>
          ) : pageState === "setting_up" ? (
            // Setting up state - loading indicator
            <>
              <CircularProgress size={48} sx={{ mt: 2 }} />
              <Typography
                sx={{ mt: 2 }}
                variant="h6"
                component="h1"
                fontWeight={500}
                textAlign="center"
              >
                {t("addDrive.settingUp")}
              </Typography>
            </>
          ) : pageState === "final_setup" ? (
            // Confirm the suggested drive setup
            <>
              <Typography
                sx={{ mt: 2 }}
                variant="h5"
                component="h1"
                fontWeight={500}
              >
                {t("addDrive.finalSetupTitle")}
              </Typography>

              <Typography
                variant="body2"
                color="text.secondary"
                textAlign="center"
              >
                {t("addDrive.finalSetupDescription")}
              </Typography>

              <Box
                component="form"
                onSubmit={handleFinish}
                sx={{
                  width: "100%",
                  display: "flex",
                  flexDirection: "column",
                  gap: 2,
                  mt: 2,
                }}
              >
                <FilledTextField
                  fullWidth
                  autoComplete="off"
                  label={t("addDrive.localDriveName")}
                  value={driveName}
                  onChange={(e) => setDriveName(e.target.value)}
                  variant="filled"
                  required
                />

                {!isReauthorize && isLinux && (
                  <RadioGroup
                    value={driveMode}
                    onChange={(e) => setDriveMode(e.target.value as DriveMode)}
                  >
                    <FormControlLabel
                      value="drive"
                      control={<Radio />}
                      label={
                        <Box>
                          <Typography variant="body2">{t("addDrive.modeDrive")}</Typography>
                          <Typography variant="caption" color="text.secondary">{t("addDrive.modeDriveHint")}</Typography>
                        </Box>
                      }
                    />
                    <FormControlLabel
                      value="sync"
                      control={<Radio />}
                      label={
                        <Box>
                          <Typography variant="body2">{t("addDrive.modeSync")}</Typography>
                          <Typography variant="caption" color="text.secondary">{t("addDrive.modeSyncHint")}</Typography>
                        </Box>
                      }
                    />
                  </RadioGroup>
                )}

                {!isReauthorize && (
                  <>
                    <FilledTextField
                      fullWidth
                      autoComplete="off"
                      label={t("addDrive.localPath")}
                      placeholder={isWindows ? t("addDrive.localPathPlaceholder") : "/home/user/Fylvo"}
                      value={localPath}
                      onChange={(e) => {
                        setLocalPath(e.target.value);
                        checkDirEmpty(e.target.value);
                        setFolderNotEmpty(false);
                      }}
                      onBlur={() => localPath && checkDirEmpty(localPath)}
                      variant="filled"
                      required
                      slotProps={{
                        input: {
                          endAdornment: (
                            <InputAdornment position="end">
                              <Button
                                onClick={handleBrowseFolder}
                                size="small"
                              >
                                {t("addDrive.browse")}
                              </Button>
                            </InputAdornment>
                          ),
                        },
                      }}
                    />
                    {folderNotEmpty && (
                      <Alert severity="error" sx={{ mt: -1 }}>
                        {t("addDrive.folderNotEmpty")}
                      </Alert>
                    )}
                  </>
                )}

                <Button
                  type="submit"
                  variant="contained"
                  size="large"
                  fullWidth
                  disabled={folderNotEmpty}
                >
                  {t("addDrive.finish")}
                </Button>

                {!isReauthorize && (
                  <Button variant="text" size="large" fullWidth onClick={handleBack}>
                    {t("addDrive.back")}
                  </Button>
                )}
              </Box>
            </>
          ) : pageState === "waiting" ? (
            // Waiting for sign-in state
            <>
              <Typography
                sx={{ mt: 2 }}
                variant="h5"
                component="h1"
                fontWeight={500}
              >
                {t("addDrive.waitingTitle")}
              </Typography>

              <Typography
                variant="body2"
                color="text.secondary"
                textAlign="center"
              >
                {t("addDrive.waitingDescription")}
              </Typography>

              <Box
                sx={{
                  width: "100%",
                  display: "flex",
                  flexDirection: "column",
                  gap: 2,
                  mt: 2,
                }}
              >
                <Button
                  variant="contained"
                  size="large"
                  fullWidth
                  onClick={handleOpenAuthorizeUrl}
                >
                  {t("addDrive.reopenBrowser")}
                </Button>

                {/* Fylvo: if no browser opens (xdg-open reports success either way), the link can
                    be pasted into one by hand. */}
                <Button
                  variant="outlined"
                  size="large"
                  fullWidth
                  onClick={handleCopyAuthorizeUrl}
                >
                  {linkCopied ? t("addDrive.linkCopied") : t("addDrive.copyLink")}
                </Button>

                {!isReauthorize && (
                  <Button variant="text" size="large" fullWidth onClick={handleBack}>
                    {t("addDrive.back")}
                  </Button>
                )}
              </Box>
            </>
          ) : (
            // Initial URL input state
            <>
              <Typography
                sx={{ mt: 2 }}
                variant="h5"
                component="h1"
                fontWeight={500}
              >
                {t("addDrive.title")}
              </Typography>

              <Typography
                variant="body2"
                color="text.secondary"
                textAlign="center"
              >
                {t("addDrive.description")}
              </Typography>

              <Box
                component="form"
                onSubmit={handleSubmit}
                sx={{
                  width: "100%",
                  display: "flex",
                  flexDirection: "column",
                  gap: 2,
                  mt: 2,
                }}
              >
                <FilledTextField
                  fullWidth
                  autoComplete="off"
                  slotProps={{
                    input: {
                      readOnly: loading,
                    },
                  }}
                  label={t("addDrive.siteUrl")}
                  placeholder={t("addDrive.siteUrlPlaceholder")}
                  value={siteUrl}
                  onChange={(e) => setSiteUrl(e.target.value)}
                  onBlur={handleUrlBlur}
                  variant="filled"
                  required
                />

                <Button
                  type="submit"
                  variant="contained"
                  size="large"
                  loading={loading}
                  fullWidth
                >
                  {t("addDrive.connect")}
                </Button>
              </Box>
            </>
          )}
        </Box>
      </Box>
      <Snackbar
        open={snackbarOpen}
        autoHideDuration={6000}
        onClose={handleCloseSnackbar}
        message={error}
      />
    </Container>
  );
}
