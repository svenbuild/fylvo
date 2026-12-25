import { Box, Fade, Grow, InputBase, Tooltip, Typography, useMediaQuery, useTheme } from "@mui/material";
import React, { memo, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { sizeToString } from "../../../../util";
import CrUri, { SearchParam } from "../../../../util/uri.ts";
import FileSmallIcon from "../FileSmallIcon.tsx";
import { FmFile } from "../GridView/GridView.tsx";
import { ColumType, ListViewColumn } from "./Column.tsx";
import ListThumbnail from "./ListThumbnail.tsx";
// @ts-ignore
import dayjs, { Dayjs } from "dayjs";
import { bindPopover } from "material-ui-popup-state";
import { usePopupState } from "material-ui-popup-state/hooks";
import HoverPopover from "material-ui-popup-state/HoverPopover";
// @ts-expect-error The package does not provide TypeScript declarations.
import Highlighter from "react-highlight-words";
import { useTranslation } from "react-i18next";
import { TransitionGroup } from "react-transition-group";
import { CustomProps, FileType, Metadata } from "../../../../api/explorer.ts";
import { bindDelayedHover } from "../../../../hooks/delayedHover.tsx";
import { useAppDispatch, useAppSelector } from "../../../../redux/hooks.ts";
import { loadFileThumb, patchCustomProp } from "../../../../redux/thunks/file.ts";
import AutoHeight from "../../../Common/AutoHeight.tsx";
import { NoWrapBox } from "../../../Common/StyledComponents.tsx";
import TimeBadge from "../../../Common/TimeBadge.tsx";
import Info from "../../../Icons/Info.tsx";
import { DisplayOption } from "../../ContextMenu/useActionDisplayOpt.ts";
import FileBadge from "../../FileBadge.tsx";
import { FmIndexContext } from "../../FmIndexContext.tsx";
import { CustomPropsItem, customPropsMetadataPrefix } from "../../Sidebar/CustomProps/CustomProps.tsx";
import { getPropsContent } from "../../Sidebar/CustomProps/CustomPropsItem.tsx";
import {
  getAlbum,
  getAperture,
  getArtist,
  getCameraMake,
  getCameraModel,
  getCountry,
  getDistrict,
  getDuration,
  getExposure,
  getExposureBias,
  getFlash,
  getFocalLength,
  getImageSize,
  getIso,
  getLensMake,
  getLensModel,
  getLocality,
  getMediaTitle,
  getPlace,
  getRegion,
  getSoftware,
  getStreet,
  takenAt,
} from "../../Sidebar/MediaInfo.tsx";
import { MediaMetaElements } from "../../Sidebar/MediaMetaCard.tsx";
import FileTagSummary from "../FileTagSummary.tsx";
import FavoriteMark from "../FavoriteMark.tsx";
import ConnectedMark, { rowUnsupported, sizeKnown, timeKnown } from "../../Connected/ConnectedMark.tsx";
import { ThumbLoadingPlaceholder, ThumbPopoverImg } from "../GridView/GridFile.tsx";
import UploadingTag from "../UploadingTag.tsx";
import { useInlineRename } from "../useInlineRename.ts";

export interface CellProps {
  file: FmFile;
  column: ListViewColumn;
  actionDisplayOpt?: DisplayOption;
  isSelected?: boolean;
  search?: SearchParam;
  fileTag?: {
    key: string;
    value: string;
  }[];
  uploading?: boolean;
  noThumb?: boolean;
  showThumb?: boolean;
  nameMeta?: { size: boolean; modified: boolean };
  thumbWidth?: number;
  thumbHeight?: number;
}

export interface ThumbPopoverProps {
  file: FmFile;
  popupState: ReturnType<typeof bindPopover>;
  thumbWidth?: number;
  thumbHeight?: number;
}

export const ThumbPopover = memo((props: ThumbPopoverProps) => {
  const { t } = useTranslation();
  const {
    file,
    popupState: { open, ...rest },
    thumbWidth,
    thumbHeight,
  } = props;

  const dispatch = useAppDispatch();
  // undefined: not loaded, null: no thumb
  const [thumbSrc, setThumbSrc] = useState<string | undefined | null>(undefined);
  const [imageLoading, setImageLoading] = useState(true);

  const onImgLoadError = useCallback(() => {
    setImageLoading(false);
    setThumbSrc(null);
  }, [setImageLoading, setThumbSrc]);

  // Fylvo: asked for each time it opens (a known one comes from memory), and for a new version of the file.
  useEffect(() => {
    if (!open) {
      return;
    }
    let cancelled = false;
    dispatch(loadFileThumb(0, file)).then((src) => {
      if (!cancelled) setThumbSrc(src);
    });
    return () => {
      cancelled = true;
    };
  }, [open, file.primary_entity]);

  const showPlaceholder = thumbSrc === undefined || (thumbSrc && imageLoading);

  return (
    <HoverPopover
      open={open}
      // Fylvo: the preview only shows; the focus stays in the list, so the keys keep working.
      disableAutoFocus
      disableEnforceFocus
      disableRestoreFocus
      anchorOrigin={{
        vertical: "bottom",
        horizontal: "center",
      }}
      transformOrigin={{
        vertical: "top",
        horizontal: "center",
      }}
      {...rest}
    >
      <AutoHeight>
        <TransitionGroup
          style={{
            width: !showPlaceholder ? "initial" : "300px",
            height: !showPlaceholder ? "100%" : "300px",
          }}
        >
          {showPlaceholder && (
            <Fade key={"loading"}>
              <ThumbLoadingPlaceholder variant={"rectangular"} />
            </Fade>
          )}
          {thumbSrc && (
            <Fade key={"image"}>
              <ThumbPopoverImg
                width={thumbWidth}
                height={thumbHeight}
                onLoad={() => setImageLoading(false)}
                onError={onImgLoadError}
                src={thumbSrc}
                draggable={false}
              />
            </Fade>
          )}
          {thumbSrc === null && (
            <Fade key={"failed"}>
              <Box sx={{ py: 0.5, px: 1, display: "flex", alignItems: "center" }} color={"text.secondary"}>
                <Info sx={{ mr: 1 }} />
                <Typography variant="body2">{t("fileManager.failedLoadPreview")}</Typography>
              </Box>
            </Fade>
          )}
        </TransitionGroup>
      </AutoHeight>
    </HoverPopover>
  );
});

const FileNameCell = memo((props: CellProps) => {
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("md"));
  const isTouch = useMediaQuery("(pointer: coarse)");
  const { file, uploading, noThumb, fileTag, search, isSelected, showThumb, nameMeta, thumbWidth, thumbHeight } = props;
  const isFolder = file.type === FileType.folder;

  const {
    isEditing,
    editValue,
    inputRef,
    onNameClick,
    onNameDoubleClick,
    onInputKeyDown,
    onInputBlur,
    onInputChange,
    stopPropagation,
  } = useInlineRename({ file, isSelected, uploading, isTouch });

  const popupState = usePopupState({
    variant: "popover",
    popupId: "thumbPreview" + file.id,
  });

  const hoverState = bindDelayedHover(popupState, 800);
  // The preview is not made for rows nobody points at; once used it stays, so it can fade out.
  const previewUsed = useRef(false);
  previewUsed.current ||= popupState.isOpen;

  const nameNode = isEditing ? (
    <InputBase
      inputRef={inputRef}
      value={editValue}
      onChange={onInputChange}
      onKeyDown={onInputKeyDown}
      onBlur={onInputBlur}
      size="small"
      fullWidth
      sx={{
        flex: 1,
        fontSize: "inherit",
        "& .MuiInputBase-input": {
          py: 0,
          px: 0.5,
          border: `1px solid ${theme.palette.primary.main}`,
          borderRadius: 0.5,
        },
      }}
    />
  ) : (
    <Tooltip title={file.name} disableInteractive>
      <NoWrapBox
        onClick={onNameClick}
        onDoubleClick={onNameDoubleClick}
        sx={rowUnsupported(file) ? { opacity: 0.6 } : undefined}
      >
        {search?.name ? (
          <Highlighter
            highlightClassName="highlight-marker"
            searchWords={search?.name}
            autoEscape={true}
            textToHighlight={file.name}
          />
        ) : (
          file.name
        )}
      </NoWrapBox>
    </Tooltip>
  );

  if (showThumb) {
    const showSize = nameMeta?.size && !isFolder && !file.metadata?.[Metadata.share_redirect] && sizeKnown(file);
    const showModified = nameMeta?.modified && timeKnown(file.updated_at);
    return (
      <>
        <div
          onClick={isEditing ? stopPropagation : undefined}
          onDoubleClick={isEditing ? stopPropagation : undefined}
          onMouseDown={isEditing ? stopPropagation : undefined}
          onMouseMove={isEditing ? stopPropagation : undefined}
          onDragStart={isEditing ? stopPropagation : undefined}
          style={{
            display: "flex",
            alignItems: "center",
            gap: theme.spacing(1),
            padding: "1px 0",
            width: "100%",
            minWidth: 0,
          }}
        >
          <div
            {...(noThumb || isMobile || isTouch ? {} : hoverState)}
            style={{ display: "flex", alignItems: "center" }}
          >
            {noThumb ? (
              <FileSmallIcon variant="list" selected={!!isSelected} file={file} />
            ) : (
              <ListThumbnail file={file} isSelected={isSelected} noThumb={noThumb} />
            )}
          </div>
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              flex: 1,
              minWidth: 0,
              gap: theme.spacing(0.25),
            }}
          >
            <div style={{ display: "flex", alignItems: "center", gap: theme.spacing(1), minWidth: 0 }}>
              <div style={{ minWidth: 0, overflow: "hidden" }}>{nameNode}</div>
              {!isEditing && <FavoriteMark file={file} />}
              {!isEditing && <ConnectedMark file={file} />}
              {!isEditing && !uploading && fileTag && fileTag.length > 0 && (
                <FileTagSummary sx={{ maxWidth: "50%" }} tags={fileTag} />
              )}
              {!isEditing && uploading && <UploadingTag sx={{ maxWidth: "50%" }} />}
            </div>
            {(showSize || showModified) && (
              <Box
                sx={{ display: "flex", alignItems: "center", gap: 1, color: "text.secondary", typography: "caption" }}
              >
                {showSize && <Box component="span">{sizeToString(file.size)}</Box>}
                {showSize && showModified && <Box component="span">·</Box>}
                {showModified && <TimeBadge variant="inherit" datetime={file.updated_at} />}
              </Box>
            )}
          </div>
        </div>
        {!noThumb && previewUsed.current && (
          <ThumbPopover
            thumbWidth={thumbWidth}
            thumbHeight={thumbHeight}
            popupState={bindPopover(popupState)}
            {...props}
          />
        )}
      </>
    );
  }

  return (
    <>
      <div
        onClick={isEditing ? stopPropagation : undefined}
        onDoubleClick={isEditing ? stopPropagation : undefined}
        onMouseDown={isEditing ? stopPropagation : undefined}
        onMouseMove={isEditing ? stopPropagation : undefined}
        onDragStart={isEditing ? stopPropagation : undefined}
        style={{
          display: "flex",
          alignItems: "center",
          gap: theme.spacing(1),
          minWidth: 0,
        }}
      >
        <div {...(noThumb || isMobile || isTouch ? {} : hoverState)}>
          <FileSmallIcon variant={"list"} selected={!!isSelected} file={file} />
        </div>

        {nameNode}
        {!isEditing && <FavoriteMark file={file} />}
        {!isEditing && <ConnectedMark file={file} />}
        {!isEditing && !uploading && fileTag && fileTag.length > 0 && (
          <FileTagSummary sx={{ maxWidth: "50%" }} tags={fileTag} />
        )}
        {!isEditing && uploading && <UploadingTag sx={{ maxWidth: "50%" }} />}
      </div>
      {!noThumb && previewUsed.current && (
        <ThumbPopover
          thumbWidth={thumbWidth}
          thumbHeight={thumbHeight}
          popupState={bindPopover(popupState)}
          {...props}
        />
      )}
    </>
  );
});

interface FolderSizeCellProps {
  file: FmFile;
}

const FolderSizeCell = memo(({ file }: FolderSizeCellProps) => {
  const { t } = useTranslation();
  if (file.type == FileType.folder || file.metadata?.[Metadata.share_redirect] || !sizeKnown(file)) {
    return <Box />;
  }
  return <Box>{sizeToString(file.size)}</Box>;
});

interface FolderDateCellProps {
  file: FmFile;
  dateType: "created" | "modified" | "expired";
}

const FolderDateCell = memo(({ file, dateType }: FolderDateCellProps) => {
  const { t } = useTranslation();
  let datetime: string | Dayjs = "";
  switch (dateType) {
    case "created":
      datetime = file.created_at;
      break;
    case "modified":
      datetime = file.updated_at;
      break;
    case "expired":
      datetime = file.metadata?.[Metadata.expected_collect_time]
        ? dayjs.unix(parseInt(file.metadata?.[Metadata.expected_collect_time]))
        : "";
  }

  if (!datetime || (typeof datetime == "string" && !timeKnown(datetime))) {
    return <Box />;
  }
  return <TimeBadge variant={"inherit"} datetime={datetime} />;
});

const FolderCell = memo(({ path }: { path: string }) => {
  return (
    <FileBadge
      clickable
      sx={{ px: 1, maxWidth: "100%" }}
      simplifiedFile={{
        path: path,
        type: FileType.folder,
      }}
    />
  );
});

interface CustomPropsCellProps {
  file: FmFile;
  customProp: CustomPropsItem;
  readOnly?: boolean;
}

const CustomPropsCell = memo(({ file, customProp, readOnly }: CustomPropsCellProps) => {
  const dispatch = useAppDispatch();
  const fmIndex = useContext(FmIndexContext);
  const [loading, setLoading] = useState(false);

  const stopPropagation = useCallback((e: React.SyntheticEvent) => {
    e.stopPropagation();
  }, []);

  const onChange = useCallback(
    (value: string) => {
      setLoading(true);
      dispatch(patchCustomProp(fmIndex, file, customProp.id, value)).finally(() => {
        setLoading(false);
      });
    },
    [dispatch, fmIndex, file, customProp.id],
  );

  return (
    <Box
      onClick={stopPropagation}
      onDoubleClick={stopPropagation}
      onMouseDown={stopPropagation}
      onMouseMove={stopPropagation}
      onDragStart={stopPropagation}
      sx={{ width: "100%" }}
    >
      {getPropsContent(customProp, onChange, loading, readOnly)}
    </Box>
  );
});

interface AddCustomPropsCellProps {
  file: FmFile;
  propDef: CustomProps;
  readOnly?: boolean;
}

const AddCustomPropsCell = memo(({ file, propDef, readOnly }: AddCustomPropsCellProps) => {
  const { t } = useTranslation();
  const dispatch = useAppDispatch();
  const fmIndex = useContext(FmIndexContext);
  const [mouseOver, setMouseOver] = useState(false);
  const [loading, setLoading] = useState(false);

  const stopPropagation = useCallback((e: React.SyntheticEvent) => {
    e.stopPropagation();
  }, []);

  const onAdd = useCallback(
    (e: React.MouseEvent) => {
      e.stopPropagation();
      if (loading) return;
      setLoading(true);
      dispatch(patchCustomProp(fmIndex, file, propDef.id, propDef.default ?? "")).finally(() => {
        setLoading(false);
      });
    },
    [dispatch, fmIndex, file, propDef, loading],
  );

  if (readOnly) {
    return <Box />;
  }

  return (
    <Box
      onClick={stopPropagation}
      onDoubleClick={stopPropagation}
      onDragStart={stopPropagation}
      onMouseEnter={() => setMouseOver(true)}
      onMouseLeave={() => setMouseOver(false)}
      sx={{ width: "100%", minHeight: "1.5em", display: "flex", alignItems: "center" }}
    >
      <Grow in={mouseOver} unmountOnExit>
        <Typography
          variant="body2"
          color="primary"
          onClick={onAdd}
          sx={{ cursor: "pointer", opacity: loading ? 0.5 : 1 }}
        >
          {t("fileManager.add")}
        </Typography>
      </Grow>
    </Box>
  );
});

const MediaElementsCell = memo(({ element }: { element?: MediaMetaElements | string }) => {
  if (!element) {
    return <Box />;
  }
  if (typeof element === "string") {
    return <Box>{element}</Box>;
  }
  return <MediaMetaElements element={element} />;
});

const Cell = memo((props: CellProps) => {
  const { t } = useTranslation();
  const customProps = useAppSelector((state) => state.siteConfig.explorer?.config?.custom_props);
  const customPropDef = useMemo(() => {
    if (!props.column.props?.custom_props_id || props.column.type !== ColumType.custom_props) {
      return undefined;
    }
    return customProps?.find((p) => p.id === props.column.props?.custom_props_id);
  }, [customProps, props.column.props?.custom_props_id, props.column.type]);

  const customProp = useMemo(() => {
    if (!customPropDef) return undefined;
    const value = props.file.metadata?.[`${customPropsMetadataPrefix}${customPropDef.id}`];
    if (value === undefined) return undefined;
    return {
      id: customPropDef.id,
      props: customPropDef,
      value: value ?? "",
    } as CustomPropsItem;
  }, [customPropDef, props.file.metadata]);

  const { file, column, uploading, fileTag, search, isSelected } = props;
  switch (column.type) {
    case ColumType.name:
      return <FileNameCell {...props} />;
    case ColumType.size:
      return <FolderSizeCell file={file} />;
    case ColumType.date_modified:
      return <FolderDateCell file={file} dateType={"modified"} />;
    case ColumType.date_created:
      return <FolderDateCell file={file} dateType={"created"} />;
    case ColumType.parent: {
      let crUrl = new CrUri(file.path);
      return <FolderCell path={crUrl.parent().toString()} />;
    }
    case ColumType.recycle_restore_parent: {
      if (!file.metadata?.[Metadata.restore_uri]) {
        return <Box />;
      }

      let crUrl = new CrUri(file.metadata[Metadata.restore_uri]);
      return <FolderCell path={crUrl.parent().toString()} />;
    }
    case ColumType.recycle_expire:
      return <FolderDateCell file={file} dateType={"expired"} />;
    case ColumType.aperture:
      return <MediaElementsCell element={getAperture(file)} />;
    case ColumType.exposure:
      return <MediaElementsCell element={getExposure(file, t)} />;
    case ColumType.iso:
      return <MediaElementsCell element={getIso(file)} />;
    case ColumType.camera_make:
      return <MediaElementsCell element={getCameraMake(file)} />;
    case ColumType.camera_model:
      return <MediaElementsCell element={getCameraModel(file)} />;
    case ColumType.lens_make:
      return <MediaElementsCell element={getLensMake(file)} />;
    case ColumType.lens_model:
      return <MediaElementsCell element={getLensModel(file)} />;
    case ColumType.focal_length:
      return <MediaElementsCell element={getFocalLength(file)} />;
    case ColumType.exposure_bias:
      return <MediaElementsCell element={getExposureBias(file)} />;
    case ColumType.flash:
      return <MediaElementsCell element={getFlash(file, t)} />;
    case ColumType.software:
      return <MediaElementsCell element={getSoftware(file)} />;
    case ColumType.taken_at:
      return <MediaElementsCell element={takenAt(file)} />;
    case ColumType.image_size:
      return (
        <Box sx={{ display: "flex" }}>{getImageSize(file)?.map((size) => <MediaElementsCell element={size} />)}</Box>
      );
    case ColumType.title:
      return <MediaElementsCell element={getMediaTitle(file)} />;
    case ColumType.artist:
      return <MediaElementsCell element={getArtist(file)} />;
    case ColumType.album:
      return <MediaElementsCell element={getAlbum(file)} />;
    case ColumType.duration:
      return <MediaElementsCell element={getDuration(file)} />;
    case ColumType.street:
      return <MediaElementsCell element={getStreet(file)} />;
    case ColumType.locality:
      return <MediaElementsCell element={getLocality(file)} />;
    case ColumType.place:
      return <MediaElementsCell element={getPlace(file)} />;
    case ColumType.district:
      return <MediaElementsCell element={getDistrict(file)} />;
    case ColumType.region:
      return <MediaElementsCell element={getRegion(file)} />;
    case ColumType.country:
      return <MediaElementsCell element={getCountry(file)} />;
    case ColumType.custom_props:
      if (customProp) {
        return (
          <CustomPropsCell file={file} customProp={customProp} readOnly={!props.actionDisplayOpt?.showCustomProps} />
        );
      }
      if (customPropDef) {
        return (
          <AddCustomPropsCell file={file} propDef={customPropDef} readOnly={!props.actionDisplayOpt?.showCustomProps} />
        );
      }
      return <Box />;
  }
});

export default Cell;
