import { SearchOutlined } from "@mui/icons-material";
import {
  Box,
  debounce,
  Dialog,
  Divider,
  Grow,
  IconButton,
  styled,
  Tooltip,
  Typography,
  useMediaQuery,
  useTheme,
} from "@mui/material";
import { TransitionProps } from "@mui/material/transitions";
import Fuse from "fuse.js";
import { forwardRef, useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { getFileList, sendFullTextSearch } from "../../../api/api.ts";
import { inConnectedStorage } from "../../../api/connected.ts";
import {
  FileResponse,
  FullTextSearchResults,
  FullTextSearchResult as FullTextSearchResultType,
} from "../../../api/explorer.ts";
import { defaultPath } from "../../../hooks/useNavigation.tsx";
import { setSearchPopup } from "../../../redux/globalStateSlice.ts";
import { useAppDispatch, useAppSelector } from "../../../redux/hooks.ts";
import { nameSearchUri, openAdvancedSearch, quickSearch } from "../../../redux/thunks/filemanager.ts";
import SessionManager from "../../../session";
import CrUri, { Filesystem } from "../../../util/uri.ts";
import AutoHeight from "../../Common/AutoHeight.tsx";
import { OutlineIconTextField } from "../../Common/Form/OutlineIconTextField.tsx";
import Options from "../../Icons/Options.tsx";
import { FileManagerIndex } from "../FileManager.tsx";
import FullSearchOption from "./FullSearchOptions.tsx";
import FullTextSearchResultList from "./FullTextSearchResult.tsx";
import FuzzySearchResult from "./FuzzySearchResult.tsx";

const StyledDialog = styled(Dialog)<{
  expanded?: boolean;
}>(({ theme, expanded }) => ({
  "& .MuiDialog-container": {
    alignItems: "flex-start",
    height: expanded ? "100%" : "initial",
  },
  "& .MuiDialog-paper": {
    margin: "52px 12px 12px",
    width: "calc(100% - 24px)",
    maxWidth: 560,
    maxHeight: "calc(100% - 64px)",
    [theme.breakpoints.down("sm")]: {
      marginTop: 56,
      maxHeight: "calc(100% - 68px)",
    },
  },
  zIndex: theme.zIndex.modal - 1,
}));

const SearchInput = styled(OutlineIconTextField)(({ theme }) => ({
  "& .MuiOutlinedInput-root": {
    height: 32,
    paddingLeft: 8,
    [theme.breakpoints.down("sm")]: { height: 40, paddingLeft: 0 },
    "@media (pointer: coarse)": { height: 40 },
    "& .MuiOutlinedInput-notchedOutline": { borderColor: "transparent" },
    "&.Mui-focused .MuiOutlinedInput-notchedOutline": {
      borderColor: theme.palette.primary.main,
      borderWidth: 1,
    },
  },
  "& .MuiInputAdornment-root": {
    color: theme.palette.text.secondary,
  },
}));

const SearchSectionLabel = styled(Typography)(({ theme }) => ({
  padding: "8px 12px 0",
  color: theme.palette.text.secondary,
  fontSize: theme.typography.caption.fontSize,
  fontWeight: 600,
}));

export const GrowDialogTransition = forwardRef(function Transition(
  props: TransitionProps & {
    children: React.ReactElement<any, any>;
  },
  ref: React.Ref<unknown>,
) {
  return <Grow ref={ref} {...props} />;
});

const nameResultCount = 20;

const SearchPopup = () => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("sm"));

  const [keywords, setKeywords] = useState("");
  const [searchedKeyword, setSearchedKeyword] = useState("");
  const [treeSearchResults, setTreeSearchResults] = useState<FileResponse[]>([]);
  // Fylvo: with what they were searched for; they are not shown for anything else.
  const [found, setFound] = useState<{ keywords: string; files: FileResponse[] }>();
  const [fullTextResults, setFullTextResults] = useState<FullTextSearchResultType[]>([]);
  const [fullTextTotal, setFullTextTotal] = useState(0);
  const [fullTextLoading, setFullTextLoading] = useState(false);
  // Fylvo: where the next page begins, 0 if there is none. Not every search engine tells it.
  const [fullTextNext, setFullTextNext] = useState<number>();
  const fullTextHasMore = fullTextNext === undefined ? fullTextResults.length < fullTextTotal : fullTextNext > 0;
  const fullTextShown = fullTextResults.length > 0 || fullTextLoading || !!fullTextNext;

  const onClose = () => {
    dispatch(setSearchPopup(false));
    setKeywords("");
    setSearchedKeyword("");
    setFullTextResults([]);
    setFullTextTotal(0);
    setFullTextNext(undefined);
  };

  const open = useAppSelector((state) => state.globalState.searchPopupOpen);
  const tree = useAppSelector((state) => state.fileManager[FileManagerIndex.main]?.tree);
  const path = useAppSelector((state) => state.fileManager[FileManagerIndex.main]?.path);
  const single_file_view = useAppSelector((state) => state.fileManager[FileManagerIndex.main]?.list?.single_file_view);
  const fullTextSearchEnabled = useAppSelector((state) => state.siteConfig.explorer?.config?.full_text_search);
  const isLoggedIn = !!SessionManager.currentLoginOrNull();

  const searchTree = useMemo(
    () =>
      debounce((request: { input: string }, callback: (results?: FileResponse[]) => void) => {
        const options = {
          includeScore: true,
          // Search in `author` and in `tags` array
          keys: ["file.name"],
        };
        const fuse = new Fuse(Object.values(tree), options);
        const result = fuse.search(
          request.input
            .split(" ")
            .filter((k) => k != "")
            .join(" "),
          { limit: 50 },
        );
        const res: FileResponse[] = [];
        result
          .filter((r) => r.item.file != undefined)
          .forEach((r) => {
            if (r.item.file) {
              res.push(r.item.file);
            }
          });
        callback(res);
      }, 400),
    [tree],
  );

  useEffect(() => {
    let active = true;

    if (keywords === "" || keywords.length < 2) {
      setTreeSearchResults([]);
      setSearchedKeyword("");
      return undefined;
    }

    searchTree({ input: keywords }, (results?: FileResponse[]) => {
      if (active) {
        setTreeSearchResults(results ?? []);
        setSearchedKeyword(keywords);
      }
    });
    return () => {
      active = false;
    };
  }, [keywords, setSearchedKeyword, searchTree]);

  const fullTextSearchDebounced = useMemo(
    () =>
      debounce((query: string) => {
        if (!fullTextSearchEnabled || !isLoggedIn) return;
        setFullTextLoading(true);
        setFullTextResults([]);
        setFullTextTotal(0);
        setFullTextNext(undefined);
        dispatch(sendFullTextSearch(query))
          .then((res: FullTextSearchResults) => {
            setFullTextResults(res.hits ?? []);
            setFullTextTotal(res.total);
            setFullTextNext(res.next);
          })
          .catch(() => {
            setFullTextResults([]);
            setFullTextTotal(0);
            setFullTextNext(undefined);
          })
          .finally(() => {
            setFullTextLoading(false);
          });
      }, 500),
    [fullTextSearchEnabled, isLoggedIn, path, dispatch],
  );

  useEffect(() => {
    if (keywords === "" || keywords.length < 2 || !fullTextSearchEnabled || !isLoggedIn) {
      setFullTextResults([]);
      setFullTextTotal(0);
      setFullTextNext(undefined);
      return;
    }

    fullTextSearchDebounced(keywords);
    return () => {
      fullTextSearchDebounced.clear();
    };
  }, [keywords, fullTextSearchDebounced, fullTextSearchEnabled, isLoggedIn]);

  const loadMoreFullText = useCallback(() => {
    if (fullTextLoading) return;
    setFullTextLoading(true);
    dispatch(sendFullTextSearch(keywords, fullTextNext ?? fullTextResults.length))
      .then((res: FullTextSearchResults) => {
        setFullTextResults((prev) => [...prev, ...(res.hits ?? [])]);
        setFullTextTotal(res.total);
        setFullTextNext(res.next);
      })
      .catch(() => {})
      .finally(() => {
        setFullTextLoading(false);
      });
  }, [keywords, fullTextNext, fullTextResults.length, fullTextLoading, dispatch]);

  const fullSearchOptions = useMemo(() => {
    if (!open || !keywords) {
      return [];
    }

    const res: string[] = [];
    const current = new CrUri(path ?? defaultPath);
    // current folder - not currently in root
    if (!current.is_root()) {
      res.push(current.toString());
    }
    // current root - not in single file view
    if (!single_file_view) {
      res.push(current.base());
    }
    // my files - user login and not my fs
    if (SessionManager.currentLoginOrNull() && !(current.fs() == Filesystem.my)) {
      res.push(defaultPath);
    }
    return res;
  }, [open, path, single_file_view, keywords]);

  // Fylvo: names found by the server while typing, the current folder first. Not in connected storages
  // (each search walks the folders at the provider).
  useEffect(() => {
    if (keywords.trim().length < 2) {
      setFound(undefined);
      return;
    }
    const abort = new AbortController();
    const timer = setTimeout(() => {
      const answers: FileResponse[][] = [];
      fullSearchOptions
        .filter((base) => !inConnectedStorage(base))
        .forEach((base, i) => {
          answers[i] = [];
          dispatch(
            getFileList(
              { uri: nameSearchUri(base, keywords) ?? base, page_size: nameResultCount, page: 0 },
              true,
              abort.signal,
            ),
          )
            .then((res) => res.files)
            .catch(() => [])
            .then((files) => {
              if (!abort.signal.aborted) {
                answers[i] = files;
                const byPath = new Map(answers.flat().map((f) => [f.path, f]));
                setFound({ keywords, files: [...byPath.values()].slice(0, nameResultCount) });
              }
            });
        });
    }, 300);
    return () => {
      clearTimeout(timer);
      abort.abort();
    };
  }, [keywords, fullSearchOptions, dispatch]);

  const nameResults = useMemo(() => (found?.keywords === keywords ? found.files : []), [found, keywords]);
  // Already listed above.
  const otherTreeResults = useMemo(
    () =>
      searchedKeyword === keywords ? treeSearchResults.filter((f) => !nameResults.some((n) => n.path == f.path)) : [],
    [treeSearchResults, searchedKeyword, keywords, nameResults],
  );

  const onEnter = useCallback(
    (e: React.KeyboardEvent) => {
      if (e.key === "Enter" && !e.nativeEvent.isComposing) {
        e.stopPropagation();
        e.preventDefault();
        if (fullSearchOptions.length > 0) {
          dispatch(quickSearch(FileManagerIndex.main, fullSearchOptions[0], keywords));
        }
      }
    },
    [fullSearchOptions, keywords],
  );

  return (
    <StyledDialog
      TransitionComponent={GrowDialogTransition}
      fullWidth
      expanded={!!keywords}
      maxWidth={"md"}
      open={!!open}
      onClose={onClose}
    >
      <Box
        sx={{
          display: "flex",
          alignItems: "center",
          gap: "4px",
          p: "4px",
        }}
      >
        <SearchInput
          icon={<SearchOutlined fontSize="small" />}
          variant="outlined"
          autoFocus
          onKeyDown={onEnter}
          value={keywords}
          onChange={(e) => setKeywords(e.target.value)}
          placeholder={t("navbar.searchFiles")}
          fullWidth
        />
        <Tooltip title={t("application:navbar.advancedSearch")}>
          <IconButton
            sx={(theme) => ({
              width: 32,
              height: 32,
              flexShrink: 0,
              color: "text.secondary",
              "&.Mui-focusVisible": { outline: `1px solid ${theme.palette.primary.main}`, outlineOffset: -1 },
              [theme.breakpoints.down("sm")]: { width: 40, height: 40 },
              "@media (pointer: coarse)": { width: 40, height: 40 },
            })}
            onClick={() => dispatch(openAdvancedSearch(FileManagerIndex.main, keywords))}
          >
            <Options />
          </IconButton>
        </Tooltip>
      </Box>

      {keywords && <Divider />}
      <Box
        sx={{
          flexGrow: 1,
          overflowY: "auto",
        }}
      >
        <AutoHeight>
          {fullSearchOptions.length > 0 && (
            <>
              <SearchSectionLabel>{t("navbar.searchFilesTitle")}</SearchSectionLabel>
              <FullSearchOption keyword={keywords} options={fullSearchOptions} />
              {(nameResults.length > 0 ||
                fullTextShown ||
                otherTreeResults.length > 0) && <Divider />}
            </>
          )}
          {nameResults.length > 0 && (
            <>
              <SearchSectionLabel>{t("navbar.filesFound")}</SearchSectionLabel>
              <FuzzySearchResult keyword={keywords} files={nameResults} />
              {(fullTextShown || otherTreeResults.length > 0) && <Divider />}
            </>
          )}
          {fullTextSearchEnabled && isLoggedIn && fullTextShown && (
            <>
              <SearchSectionLabel>{t("navbar.fullTextSearch")}</SearchSectionLabel>
              <FullTextSearchResultList
                results={fullTextResults}
                loading={fullTextLoading}
                hasMore={fullTextHasMore}
                onLoadMore={loadMoreFullText}
              />
              {otherTreeResults.length > 0 && <Divider />}
            </>
          )}
          {otherTreeResults.length > 0 && (
            <>
              <SearchSectionLabel>{t("navbar.recentlyViewed")}</SearchSectionLabel>
              <FuzzySearchResult keyword={searchedKeyword} files={otherTreeResults} />
            </>
          )}
        </AutoHeight>
      </Box>
    </StyledDialog>
  );
};

export default SearchPopup;
