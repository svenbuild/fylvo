package types

import (
	"encoding/json"
	"time"
)

// UserSetting other user settings
type (
	UserSetting struct {
		ProfileOff          bool                     `json:"profile_off,omitempty"`
		PreferredTheme      string                   `json:"preferred_theme,omitempty"`
		VersionRetention    bool                     `json:"version_retention,omitempty"`
		VersionRetentionExt []string                 `json:"version_retention_ext,omitempty"`
		VersionRetentionMax int                      `json:"version_retention_max,omitempty"`
		Pined               []PinedFile              `json:"pined,omitempty"`
		Language            string                   `json:"email_language,omitempty"`
		DisableViewSync     bool                     `json:"disable_view_sync,omitempty"`
		FsViewMap           map[string]ExplorerView  `json:"fs_view_map,omitempty"`
		ShareLinksInProfile ShareLinksInProfileLevel `json:"share_links_in_profile,omitempty"`
		// FylvoMustChangePassword: the person has to set a new password at the next sign-in
		// (see inventory/fylvo_password_change.go). Only the admin and the change itself write it.
		FylvoMustChangePassword bool `json:"fylvo_must_change_password,omitempty"`
		// FylvoPrefs: what the person customized (sidebar, start page, density, ...). Empty means
		// everything as before; see service/fylvo/fylvo_prefs.go for the defaults.
		FylvoPrefs *FylvoPrefs `json:"fylvo_prefs,omitempty"`
		// FylvoFavorites: starred files, newest last. Private to the account.
		FylvoFavorites []FylvoFavorite `json:"fylvo_favorites,omitempty"`
	}

	// FylvoPrefs holds only the parts the person saved; a nil field falls back to the default.
	FylvoPrefs struct {
		// No omitempty: an empty list someone saved stays an empty list (nil is stored as null).
		Sidebar   []FylvoSidebarItem `json:"sidebar"`
		Home      []FylvoHomeWidget  `json:"home"`
		StartPage *string            `json:"start_page,omitempty"`
		Density   string             `json:"density,omitempty"`
		Mode      string             `json:"mode,omitempty"`
		Mobile    json.RawMessage    `json:"mobile,omitempty"`
	}

	FylvoSidebarItem struct {
		Type     string `json:"type"`
		Category string `json:"category,omitempty"`
		Uri      string `json:"uri,omitempty"`
		Name     string `json:"name,omitempty"`
		ID       string `json:"id,omitempty"`
		Hidden   bool   `json:"hidden,omitempty"`
	}

	FylvoHomeWidget struct {
		Type   string `json:"type"`
		Hidden bool   `json:"hidden,omitempty"`
	}

	FylvoFavorite struct {
		FileID int       `json:"id"`
		At     time.Time `json:"at"`
	}

	ShareLinksInProfileLevel string

	PinedFile struct {
		Uri  string `json:"uri"`
		Name string `json:"name,omitempty"`
	}

	// GroupSetting other group settings
	GroupSetting struct {
		CompressSize          int64                  `json:"compress_size,omitempty"` // compressible size
		DecompressSize        int64                  `json:"decompress_size,omitempty"`
		RemoteDownloadOptions map[string]interface{} `json:"remote_download_options,omitempty"` // offline download group settings
		SourceBatchSize       int                    `json:"source_batch,omitempty"`
		Aria2BatchSize        int                    `json:"aria2_batch,omitempty"`
		MaxWalkedFiles        int                    `json:"max_walked_files,omitempty"`
		TrashRetention        int                    `json:"trash_retention,omitempty"`
		RedirectedSource      bool                   `json:"redirected_source,omitempty"`
	}

	// PolicySetting non-public storage policy properties
	PolicySetting struct {
		// Upyun access token
		Token string `json:"token"`
		// allowed file extensions
		FileType []string `json:"file_type"`
		// IsFileTypeDenyList Whether above list is a deny list.
		IsFileTypeDenyList bool `json:"is_file_type_deny_list,omitempty"`
		// FileRegexp file extension regular expression
		NameRegexp string `json:"file_regexp,omitempty"`
		// IsNameRegexp Whether above regexp is a deny list.
		IsNameRegexpDenyList bool `json:"is_name_regexp_deny_list,omitempty"`
		// OauthRedirect Oauth redirect URL
		OauthRedirect string `json:"od_redirect,omitempty"`
		// CustomProxy whether to use custom-proxy to get file content
		CustomProxy bool `json:"custom_proxy,omitempty"`
		// ProxyServer reverse proxy address
		ProxyServer string `json:"proxy_server,omitempty"`
		// InternalProxy whether to use Cloudreve internal proxy to get file content
		InternalProxy bool `json:"internal_proxy,omitempty"`
		// OdDriver OneDrive drive locator
		OdDriver string `json:"od_driver,omitempty"`
		// Region region code
		Region string `json:"region,omitempty"`
		// ServerSideEndpoint endpoint used for server-side requests, falls back to the Policy.Server field when empty
		ServerSideEndpoint string `json:"server_side_endpoint,omitempty"`
		// part size for multipart uploads
		ChunkSize int64 `json:"chunk_size,omitempty"`
		// API request limit per second to the storage backend
		TPSLimit float64 `json:"tps_limit,omitempty"`
		// API request burst limit per second
		TPSLimitBurst int `json:"tps_limit_burst,omitempty"`
		// Set this to `true` to force the request to use path-style addressing,
		// i.e., `http://s3.amazonaws.com/BUCKET/KEY `
		S3ForcePathStyle bool `json:"s3_path_style"`
		// File extensions that support thumbnail generation using native policy API.
		ThumbExts []string `json:"thumb_exts,omitempty"`
		// Whether to support all file extensions for thumbnail generation.
		ThumbSupportAllExts bool `json:"thumb_support_all_exts,omitempty"`
		// ThumbMaxSize indicates the maximum allowed size of a thumbnail. 0 indicates that no limit is set.
		ThumbMaxSize int64 `json:"thumb_max_size,omitempty"`
		// Whether to upload file through server's relay.
		Relay bool `json:"relay,omitempty"`
		// Whether to pre allocate space for file before upload in physical disk.
		PreAllocate bool `json:"pre_allocate,omitempty"`
		// MediaMetaExts file extensions that support media meta generation using native policy API.
		MediaMetaExts []string `json:"media_meta_exts,omitempty"`
		// MediaMetaGeneratorProxy whether to use local proxy to generate media meta.
		MediaMetaGeneratorProxy bool `json:"media_meta_generator_proxy,omitempty"`
		// ThumbGeneratorProxy whether to use local proxy to generate thumbnail.
		ThumbGeneratorProxy bool `json:"thumb_generator_proxy,omitempty"`
		// NativeMediaProcessing whether to use native media processing API from storage provider.
		NativeMediaProcessing bool `json:"native_media_processing"`
		// S3DeleteBatchSize the number of objects to delete in each batch.
		S3DeleteBatchSize int `json:"s3_delete_batch_size,omitempty"`
		// StreamSaver whether to use stream saver to download file in Web.
		StreamSaver bool `json:"stream_saver,omitempty"`
		// UseCname whether to use CNAME for endpoint (OSS).
		UseCname bool `json:"use_cname,omitempty"`
		// CDN domain does not need to be signed.
		SourceAuth bool `json:"source_auth,omitempty"`
		// QiniuUploadCdn whether to use CDN for Qiniu upload.
		QiniuUploadCdn bool `json:"qiniu_upload_cdn,omitempty"`
		// ChunkConcurrency the number of chunks to upload concurrently.
		ChunkConcurrency int `json:"chunk_concurrency,omitempty"`
		// Whether to enable file encryption.
		Encryption bool `json:"encryption,omitempty"`
	}

	FileType         int
	EntityType       int
	GroupPermission  int
	FilePermission   int
	DavAccountOption int
	NodeCapability   int

	NodeSetting struct {
		Provider            DownloaderProvider `json:"provider,omitempty"`
		*QBittorrentSetting `json:"qbittorrent,omitempty"`
		*Aria2Setting       `json:"aria2,omitempty"`
		// download monitoring interval
		Interval       int  `json:"interval,omitempty"`
		WaitForSeeding bool `json:"wait_for_seeding,omitempty"`
		// URLValidation controls SSRF policy applied to user-supplied URLs
		// fetched by this node's downloader. nil means the secure default
		// (validation on, no extra allowlist) — existing nodes upgraded in
		// place stay protected without admin action.
		URLValidation *URLValidationSetting `json:"url_validation,omitempty"`
	}

	URLValidationSetting struct {
		// Disabled turns the SSRF check off entirely on this node. Only set
		// this when the downloader runs in a network segment that cannot
		// reach any internal asset (e.g. dedicated egress namespace).
		Disabled bool `json:"disabled,omitempty"`
		// AllowedHosts is a list of hostnames or IP literals that bypass all
		// checks. Exact, case-insensitive match against url.Hostname().
		AllowedHosts []string `json:"allowed_hosts,omitempty"`
		// AllowedCIDRs is a list of CIDR blocks (IPv4 or IPv6) whose IPs are
		// treated as safe even if they would otherwise be rejected (private,
		// link-local, etc.). Use this to whitelist a LAN range like
		// "192.168.10.0/24" so a local NAS can be fetched.
		AllowedCIDRs []string `json:"allowed_cidrs,omitempty"`
	}

	DownloaderProvider string

	QBittorrentSetting struct {
		Server   string         `json:"server,omitempty"`
		User     string         `json:"user,omitempty"`
		Password string         `json:"password,omitempty"`
		Options  map[string]any `json:"options,omitempty"`
		TempPath string         `json:"temp_path,omitempty"`
	}

	Aria2Setting struct {
		Server   string         `json:"server,omitempty"`
		Token    string         `json:"token,omitempty"`
		Options  map[string]any `json:"options,omitempty"`
		TempPath string         `json:"temp_path,omitempty"`
	}

	TaskPublicState struct {
		Error            string          `json:"error,omitempty"`
		ErrorHistory     []string        `json:"error_history,omitempty"`
		ExecutedDuration time.Duration   `json:"executed_duration,omitempty"`
		RetryCount       int             `json:"retry_count,omitempty"`
		ResumeTime       int64           `json:"resume_time,omitempty"`
		SlaveTaskProps   *SlaveTaskProps `json:"slave_task_props,omitempty"`
	}

	SlaveTaskProps struct {
		NodeID            int    `json:"node_id,omitempty"`
		MasterSiteURl     string `json:"master_site_u_rl,omitempty"`
		MasterSiteID      string `json:"master_site_id,omitempty"`
		MasterSiteVersion string `json:"master_site_version,omitempty"`
	}

	EntityProps struct {
		UnlinkOnly      bool             `json:"unlink_only,omitempty"`
		EncryptMetadata *EncryptMetadata `json:"encrypt_metadata,omitempty"`
	}

	Cipher string

	EncryptMetadata struct {
		Algorithm    Cipher `json:"algorithm"`
		Key          []byte `json:"key"`
		KeyPlainText []byte `json:"key_plain_text,omitempty"`
		IV           []byte `json:"iv"`
	}

	DavAccountProps struct {
	}

	PolicyType string

	FileProps struct {
		View *ExplorerView `json:"view,omitempty"`
	}

	ExplorerView struct {
		PageSize       int              `json:"page_size" binding:"min=50"`
		Order          string           `json:"order,omitempty" binding:"max=255"`
		OrderDirection string           `json:"order_direction,omitempty" binding:"eq=asc|eq=desc"`
		View           string           `json:"view,omitempty" binding:"eq=list|eq=grid|eq=gallery"`
		Thumbnail      bool             `json:"thumbnail,omitempty"`
		GalleryWidth   int              `json:"gallery_width,omitempty" binding:"min=50,max=500"`
		Columns        []ListViewColumn `json:"columns,omitempty" binding:"max=1000"`
	}

	ListViewColumn struct {
		Type  int             `json:"type" binding:"min=0"`
		Width *int            `json:"width,omitempty"`
		Props *ColumTypeProps `json:"props,omitempty"`
	}

	ColumTypeProps struct {
		MetadataKey   string `json:"metadata_key,omitempty" binding:"max=255"`
		CustomPropsID string `json:"custom_props_id,omitempty" binding:"max=255"`
	}

	ShareProps struct {
		// Whether to share view setting from owner
		ShareView bool `json:"share_view,omitempty"`
		// Whether to automatically show readme file in share view
		ShowReadMe bool `json:"show_read_me,omitempty"`
		// Fylvo: the share is open to the listed members only, not to everybody who has the link.
		// Set when the share is created and never changed afterwards, so that removing the
		// last member cannot turn a private share into a public link.
		MemberOnly bool `json:"member_only,omitempty"`
		// Fylvo: users who may open a member-only share.
		Members []ShareMember `json:"members,omitempty"`
		// Fylvo: visitors of the link may add files and folders to the shared folder.
		AllowUpload bool `json:"allow_upload,omitempty"`
		// Fylvo: visitors add files but do not see what the folder holds (a drop box).
		HideContent bool `json:"hide_content,omitempty"`
		// Fylvo: the most that may be uploaded over the link in total, in bytes. 0 is no limit.
		UploadLimit int64 `json:"upload_limit,omitempty"`
		// Fylvo: bytes of the uploads started over the link so far.
		Uploaded int64 `json:"uploaded,omitempty"`
	}

	// ShareMember is a user with access to a member-only share.
	ShareMember struct {
		UserID int `json:"user_id"`
		// CanEdit lets the member change the content of the shared folder.
		CanEdit bool `json:"can_edit,omitempty"`
		// AddedAt is when the user became a member; nil for members from before it was kept.
		AddedAt *time.Time `json:"added_at,omitempty"`
	}

	OAuthClientProps struct {
		Description     string `json:"description,omitempty"`
		Icon            string `json:"icon,omitempty"`
		RefreshTokenTTL int64  `json:"refresh_token_ttl,omitempty"` // in seconds, 0 means default
	}

	FileTypeIconSetting struct {
		Exts      []string `json:"exts"`
		Icon      string   `json:"icon,omitempty"`
		Color     string   `json:"color,omitempty"`
		ColorDark string   `json:"color_dark,omitempty"`
		Img       string   `json:"img,omitempty"`
	}
)

const (
	GroupPermissionIsAdmin = GroupPermission(iota)
	GroupPermissionIsAnonymous
	GroupPermissionShare
	GroupPermissionWebDAV
	GroupPermissionArchiveDownload
	GroupPermissionArchiveTask
	GroupPermissionWebDAVProxy
	GroupPermissionShareDownload
	GroupPermission_CommunityPlaceholder1
	GroupPermissionRemoteDownload
	GroupPermission_CommunityPlaceholder2
	GroupPermissionRedirectedSource // not used
	GroupPermissionAdvanceDelete
	GroupPermission_CommunityPlaceholder3
	GroupPermission_CommunityPlaceholder4
	GroupPermissionSetExplicitUser_placeholder
	GroupPermissionIgnoreFileOwnership // not used
	GroupPermissionUniqueRedirectDirectLink
)

// GroupPermissionConnectedStorage Fylvo: members may connect storages at other providers.
// The number leaves room for permissions the original project may still add.
const GroupPermissionConnectedStorage = GroupPermission(40)

const (
	NodeCapabilityNone NodeCapability = iota
	NodeCapabilityCreateArchive
	NodeCapabilityExtractArchive
	NodeCapabilityRemoteDownload
	NodeCapability_CommunityPlaceholder
)

const (
	FileTypeFile FileType = iota
	FileTypeFolder
)

const (
	EntityTypeVersion EntityType = iota
	EntityTypeThumbnail
	EntityTypeLivePhoto
)

func FileTypeFromString(s string) FileType {
	switch s {
	case "file":
		return FileTypeFile
	case "folder":
		return FileTypeFolder
	}
	return -1
}

const (
	DavAccountReadOnly DavAccountOption = iota
	DavAccountProxy
	DavAccountDisableSysFiles
)

const (
	PolicyTypeLocal  = "local"
	PolicyTypeQiniu  = "qiniu"
	PolicyTypeUpyun  = "upyun"
	PolicyTypeOss    = "oss"
	PolicyTypeCos    = "cos"
	PolicyTypeS3     = "s3"
	PolicyTypeKs3    = "ks3"
	PolicyTypeOd     = "onedrive"
	PolicyTypeRemote = "remote"
	PolicyTypeObs    = "obs"
)

const (
	DownloaderProviderAria2       = DownloaderProvider("aria2")
	DownloaderProviderQBittorrent = DownloaderProvider("qbittorrent")
)

type (
	ViewerAction string
	ViewerType   string
)

const (
	ViewerActionView = "view"
	ViewerActionEdit = "edit"

	ViewerTypeBuiltin = "builtin"
	ViewerTypeWopi    = "wopi"
	ViewerTypeCustom  = "custom"
)

type (
	Viewer struct {
		ID                      string                             `json:"id"`
		Type                    ViewerType                         `json:"type"`
		DisplayName             string                             `json:"display_name"`
		Exts                    []string                           `json:"exts"`
		Url                     string                             `json:"url,omitempty"`
		Icon                    string                             `json:"icon,omitempty"`
		WopiActions             map[string]map[ViewerAction]string `json:"wopi_actions,omitempty"`
		Props                   map[string]string                  `json:"props,omitempty"`
		MaxSize                 int64                              `json:"max_size,omitempty"`
		Disabled                bool                               `json:"disabled,omitempty"`
		Templates               []NewFileTemplate                  `json:"templates,omitempty"`
		Platform                string                             `json:"platform,omitempty"`
		RequiredGroupPermission []GroupPermission                  `json:"required_group_permission,omitempty"`
	}
	ViewerGroup struct {
		Viewers []Viewer `json:"viewers"`
	}

	DefaultViewerMapping map[string]string

	NewFileTemplate struct {
		Ext         string `json:"ext"`
		DisplayName string `json:"display_name"`
	}
)

type (
	CustomPropsType string
	CustomProps     struct {
		ID      string          `json:"id"`
		Name    string          `json:"name"`
		Type    CustomPropsType `json:"type"`
		Max     int             `json:"max,omitempty"`
		Min     int             `json:"min,omitempty"`
		Default string          `json:"default,omitempty"`
		Options []string        `json:"options,omitempty"`
		Icon    string          `json:"icon,omitempty"`
	}
)

const (
	CustomPropsTypeText        = "text"
	CustomPropsTypeNumber      = "number"
	CustomPropsTypeBoolean     = "boolean"
	CustomPropsTypeSelect      = "select"
	CustomPropsTypeMultiSelect = "multi_select"
	CustomPropsTypeLink        = "link"
	CustomPropsTypeRating      = "rating"
)

const (
	ProfilePublicShareOnly = ShareLinksInProfileLevel("")
	ProfileAllShare        = ShareLinksInProfileLevel("all_share")
	ProfileHideShare       = ShareLinksInProfileLevel("hide_share")
)

const (
	CipherAES256CTR Cipher = "aes-256-ctr"
)

// ConnectedStorageProps Fylvo: what is kept about a connected storage besides its token.
type ConnectedStorageProps struct {
	// DriveID and DriveType name the drive of a OneDrive account.
	DriveID   string `json:"drive_id,omitempty"`
	DriveType string `json:"drive_type,omitempty"`
	// Scopes as granted by the provider.
	Scopes string `json:"scopes,omitempty"`
	// View is the view setting of the storage in the file list.
	View *ExplorerView `json:"view,omitempty"`
}

const (
	ScopeProfile               = "profile"
	ScopeEmail                 = "email"
	ScopeOpenID                = "openid"
	ScopeOfflineAccess         = "offline_access"
	ScopeUserInfoRead          = "UserInfo.Read"
	ScopeUserInfoWrite         = "UserInfo.Write"
	ScopeUserSecurityInfoRead  = "UserSecurityInfo.Read"
	ScopeUserSecurityInfoWrite = "UserSecurityInfo.Write"
	ScopeWorkflowRead          = "Workflow.Read"
	ScopeWorkflowWrite         = "Workflow.Write"
	ScopeAdminRead             = "Admin.Read"
	ScopeAdminWrite            = "Admin.Write"
	ScopeFilesRead             = "Files.Read"
	ScopeFilesWrite            = "Files.Write"
	ScopeSharesRead            = "Shares.Read"
	ScopeSharesWrite           = "Shares.Write"
	ScopeFinanceRead           = "Finance.Read"
	ScopeFinanceWrite          = "Finance.Write"
	ScopeDavAccountRead        = "DavAccount.Read"
	ScopeDavAccountWrite       = "DavAccount.Write"
)
