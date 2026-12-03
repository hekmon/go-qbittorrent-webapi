package qbtapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/hekmon/cunits/v3"
)

/*
	Application
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#application
*/

const (
	applicationAPIName = "app"
)

// GetApplicationVersion returns the application version, without the "v" the server writes ("5.3.1" for the
// server answer "v5.3.1", see ParseVersion). Compare it with Version.AtLeast, e.g. with the minimum version a
// method documents or MinSupportedQBittorrentVersion.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-application-version
func (c *Client) GetApplicationVersion(ctx context.Context) (version Version, err error) {
	version, err = c.getVersion(ctx, "version")
	return
}

// GetAPIVersion returns the WebAPI version (e.g. "2.11.4"; "2.12.0" for the server answer "2.12", see
// ParseVersion). Compare it with Version.AtLeast, e.g. with MinSupportedWebAPIVersion.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-api-version
func (c *Client) GetAPIVersion(ctx context.Context) (version Version, err error) {
	version, err = c.getVersion(ctx, "webapiVersion")
	return
}

// getVersion is the shared implementation of GetApplicationVersion and GetAPIVersion.
func (c *Client) getVersion(ctx context.Context, methodName string) (version Version, err error) {
	req, err := c.requestBuild(ctx, "GET", applicationAPIName, methodName, nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var raw string
	if err = c.requestExecute(req, &raw, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	if version, err = ParseVersion(raw); err != nil {
		err = fmt.Errorf("parsing the version the server sent failed: %w", err)
	}
	return
}

// BuildInfo contains the build information (versions of the libraries) of the server.
type BuildInfo struct {
	Qt         string `json:"qt"`         // Qt version: the one the server was built with on qBittorrent ≤ 5.2, the one it runs with from 5.3 on
	LibTorrent string `json:"libtorrent"` // libtorrent version
	Boost      string `json:"boost"`      // Boost version
	OpenSSL    string `json:"openssl"`    // OpenSSL version
	Bitness    int    `json:"bitness"`    // Application bitness (e.g. 64-bit)
	// undocumented
	Platform string `json:"platform"` // Target system of the build: "linux", "macos", "windows" or "unknown" (fixed when the server is built)
	Zlib     string `json:"zlib"`     // zlib version
}

// GetBuildInfo returns the build information of the server.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-build-info
func (c *Client) GetBuildInfo(ctx context.Context) (infos BuildInfo, err error) {
	req, err := c.requestBuild(ctx, "GET", applicationAPIName, "buildInfo", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &infos, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// Shutdown shuts down the remote qBittorrent application.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#shutdown-application
func (c *Client) Shutdown(ctx context.Context) (err error) {
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "shutdown", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Get application preferences
*/

// GetApplicationPreferences retrieves the application preferences. Only the keys sent by the server are
// non nil: the set of keys depends on the server version (see the version notes of each field).
// The result contains secrets (passwords, and the WebUI API key on qBittorrent ≥ 5.2): do not log it carelessly.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-application-preferences
func (c *Client) GetApplicationPreferences(ctx context.Context) (appPrefs ApplicationPreferences, err error) {
	req, err := c.requestBuild(ctx, "GET", applicationAPIName, "preferences", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &appPrefs, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Set application preferences
*/

// SetApplicationPreferences updates the application preferences: only the non nil fields are sent
// (targeted update). Keys unknown to the server (see the version notes of each field) are silently ignored.
//
// Passing back the whole result of GetApplicationPreferences is supported and changes nothing (one exception, see
// the WebUI credentials below).
// Keep in mind the pairs the server handles together:
//   - share limits (MaxRatioEnabled / MaxRatio, MaxSeedingTimeEnabled / MaxSeedingTime,
//     MaxInactiveSeedingTimeEnabled / MaxInactiveSeedingTime): a false *Enabled field disables the limit
//     whatever its value. To set a limit, send the *Enabled field as true together with the value:
//     qBittorrent ≤ 5.1 ignores the value sent alone, qBittorrent ≥ 5.2 accepts the value alone. A true
//     *Enabled field without its value is refused before any request: qBittorrent ≤ 5.1 would read the absent
//     value as 0 and every seeding torrent would reach the limit at once (and be stopped, or removed with
//     MaxRatioAct), qBittorrent ≥ 5.2 ignores it.
//   - scheduler times (ScheduleFromHour / ScheduleFromMin, ScheduleToHour / ScheduleToMin): an hour is only
//     applied when its minute is sent too.
//   - RandomPort: true picks a random listening port and makes the server ignore ListenPort.
//
// The WebUI credentials are checked before any request with the rules of qBittorrent ≥ 5.2, on every version:
// WebUIUsername of at least 3 characters (UTF-16 code units) without ":", WebUIPassword of at least 6 (the WebUI
// of every v5 version checks the lengths, the one of qBittorrent ≤ 5.1 not the ":"). qBittorrent ≤ 5.1 stores
// any username sent through the API: the preferences read from such a server holding a username these rules
// refuse (set by another client) are refused whole, send them without WebUIUsername. A 400 HTTPError can still
// mean a partial update: the server applies the keys in order and stops at the first one it refuses, the
// earlier ones staying applied (read the preferences back).
//
// The alternative speed limits mode is not a preference: save and restore it with
// GetAlternativeSpeedLimitsState / SetAlternativeSpeedLimitsState (enabling the scheduler, SchedulerEnabled,
// may switch it at once).
//
// The server silently normalizes some values: an invalid AnnounceIP or CurrentInterfaceAddress becomes "", a
// ShutdownTimeout below -1 is ignored, the ports (WebUIPort, ProxyPort) wrap modulo 65536, a pointer to a nil
// ScanDirs map (sent as null) removes every watched folder, like a pointer to an empty one, BannedIPs is
// cleaned (see there) and qBittorrent ≥ 5.1.2 trims the autorun programs.
//
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-application-preferences
func (c *Client) SetApplicationPreferences(ctx context.Context, appPrefs ApplicationPreferences) (err error) {
	if err = appPrefs.validate(); err != nil {
		err = fmt.Errorf("invalid preferences: %w", err)
		return
	}
	// First we need to marshal the prefs as json
	data, err := json.Marshal(appPrefs)
	if err != nil {
		err = fmt.Errorf("marshaling preferences failed: %w", err)
		return
	}
	// Continue normally
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "setPreferences", map[string]string{
		"json": string(data),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// WebUI credentials rules of qBittorrent ≥ 5.2 (appcontroller.cpp), lengths in UTF-16 code units (QString).
const (
	webUIUsernameMinLength = 3
	webUIPasswordMinLength = 6
	webUIUsernameForbidden = ":"
)

// utf16Length returns the length of s in UTF-16 code units, the length of a QString.
func utf16Length(s string) (length int) {
	for _, r := range s {
		length += max(utf16.RuneLen(r), 1) // an invalid rune is sent as U+FFFD (json.Marshal): 1 unit
	}
	return
}

// validate refuses the preferences the server would apply wrongly (see SetApplicationPreferences).
func (ap ApplicationPreferences) validate() (err error) {
	for _, limit := range []struct {
		enabled  *bool
		valueSet bool
		names    string
	}{
		{ap.MaxRatioEnabled, ap.MaxRatio != nil, "MaxRatioEnabled requires MaxRatio"},
		{ap.MaxSeedingTimeEnabled, ap.MaxSeedingTime != nil, "MaxSeedingTimeEnabled requires MaxSeedingTime"},
		{ap.MaxInactiveSeedingTimeEnabled, ap.MaxInactiveSeedingTime != nil, "MaxInactiveSeedingTimeEnabled requires MaxInactiveSeedingTime"},
	} {
		if limit.enabled != nil && *limit.enabled && !limit.valueSet {
			err = fmt.Errorf("%s (qBittorrent ≤ 5.1 would set the limit to 0, newer servers ignore it)", limit.names)
			return
		}
	}
	if ap.WebUIUsername != nil {
		if utf16Length(*ap.WebUIUsername) < webUIUsernameMinLength {
			err = fmt.Errorf("WebUIUsername must be at least %d characters long", webUIUsernameMinLength)
			return
		}
		if strings.Contains(*ap.WebUIUsername, webUIUsernameForbidden) {
			err = fmt.Errorf("WebUIUsername can't contain %q", webUIUsernameForbidden)
			return
		}
	}
	if ap.WebUIPassword != nil && utf16Length(*ap.WebUIPassword) < webUIPasswordMinLength {
		err = fmt.Errorf("WebUIPassword must be at least %d characters long", webUIPasswordMinLength)
		return
	}
	return
}

// ApplicationPreferences references all the user preferences within the remote server.
// When getting preferences, every key sent by the server is set (non nil). When setting preferences only
// non nil pointers will be passed to the final payload (targeted update).
//
// Unlike the other structs of this library, the fields keep the raw wire scalar types (no Speed, time.Duration
// or cunits.Bits conversion): the unit of every numeric field is given in its comment (taken from the server
// sources, which sometimes contradict the wiki). Fields not sent by every qBittorrent v5 version carry a
// version note.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-application-preferences
type ApplicationPreferences struct {
	/* Behavior */
	Locale *string `json:"locale,omitempty"` // Currently selected language (e.g. en_GB for English)
	// undocumented
	PerformanceWarning *bool `json:"performance_warning,omitempty"` // True if libtorrent performance warnings are logged
	// undocumented
	StatusBarExternalIP *bool `json:"status_bar_external_ip,omitempty"` // True if the external IP addresses are displayed in the status bar (qBittorrent ≥ 5.1)
	// undocumented
	ConfirmTorrentDeletion *bool `json:"confirm_torrent_deletion,omitempty"` // True if a confirmation is asked before deleting torrents (qBittorrent ≥ 5.1)
	// undocumented
	StoreSearchJobs *bool `json:"store_search_jobs,omitempty"` // True if search jobs are saved and restored on restart (qBittorrent ≥ 5.3)
	// undocumented
	StoreSearchJobResults *bool `json:"store_search_job_results,omitempty"` // True if the results of the saved search jobs are saved too (qBittorrent ≥ 5.3)
	// undocumented
	FileLogEnabled *bool `json:"file_log_enabled,omitempty"` // True if the log is written to a file
	// undocumented
	FileLogPath *string `json:"file_log_path,omitempty"` // Folder where the log file is written
	// undocumented
	FileLogBackupEnabled *bool `json:"file_log_backup_enabled,omitempty"` // True if the log file is backed up (rotated) once it reaches FileLogMaxSize
	// undocumented
	FileLogMaxSize *int `json:"file_log_max_size,omitempty"` // Size of the log file that triggers a backup (KiB)
	// undocumented
	FileLogDeleteOld *bool `json:"file_log_delete_old,omitempty"` // True if the log backups older than FileLogAge are deleted
	// undocumented
	FileLogAge *int `json:"file_log_age,omitempty"` // Age of the log backups to delete, in FileLogAgeType units
	// undocumented
	FileLogAgeType *int `json:"file_log_age_type,omitempty"` // Unit of FileLogAge: 0 = days, 1 = months, 2 = years
	// undocumented
	DeleteTorrentContentFiles *bool `json:"delete_torrent_content_files,omitempty"` // True if deleting the content files is preselected when removing a torrent

	/* Downloads */
	// undocumented
	TorrentContentLayout *ContentLayout `json:"torrent_content_layout,omitempty"` // Default content layout of the new torrents (replaces create_subfolder_enabled)
	// undocumented
	AddToTopOfQueue *bool `json:"add_to_top_of_queue,omitempty"` // True if new torrents are added to the top of the queue
	// undocumented
	AddStoppedEnabled *bool `json:"add_stopped_enabled,omitempty"` // True if new torrents are added stopped (replaces start_paused_enabled)
	// undocumented
	TorrentStopCondition *StopCondition `json:"torrent_stop_condition,omitempty"` // Default condition that stops the new torrents
	// undocumented
	MergeTrackers      *bool                      `json:"merge_trackers,omitempty"`       // True if the trackers of a torrent added again are merged into the existing torrent
	AutoDeleteMode     *TorrentFileAutoDeleteMode `json:"auto_delete_mode,omitempty"`     // Deletion of the .torrent files once added
	PreallocateAll     *bool                      `json:"preallocate_all,omitempty"`      // True if disk space should be pre-allocated for all files
	IncompleteFilesExt *bool                      `json:"incomplete_files_ext,omitempty"` // True if ".!qB" should be appended to incomplete files
	// undocumented
	UseUnwantedFolder         *bool   `json:"use_unwanted_folder,omitempty"`           // True if the files not selected for download are kept in a ".unwanted" folder
	AutoTMMEnabled            *bool   `json:"auto_tmm_enabled,omitempty"`              // True if Automatic Torrent Management is enabled by default
	TorrentChangedTMMEnabled  *bool   `json:"torrent_changed_tmm_enabled,omitempty"`   // True if torrent should be relocated when its Category changes
	SavePathChangedTMMEnabled *bool   `json:"save_path_changed_tmm_enabled,omitempty"` // True if torrent should be relocated when the default save path changes
	CategoryChangedTMMEnabled *bool   `json:"category_changed_tmm_enabled,omitempty"`  // True if torrent should be relocated when its Category's save path changes
	SavePath                  *string `json:"save_path,omitempty"`                     // Default save path for torrents, separated by slashes
	TempPathEnabled           *bool   `json:"temp_path_enabled,omitempty"`             // True if folder for incomplete torrents is enabled
	TempPath                  *string `json:"temp_path,omitempty"`                     // Path for incomplete torrents, separated by slashes
	// undocumented
	UseCategoryPathsInManualMode *bool `json:"use_category_paths_in_manual_mode,omitempty"` // True if the category paths are used by the torrents not managed by Automatic Torrent Management
	// undocumented
	UseSubcategories *bool `json:"use_subcategories,omitempty"` // True if subcategories are enabled (qBittorrent ≤ 5.1, always enabled since 5.2)
	// undocumented
	TorrentFilesBackupEnabled *bool `json:"torrent_files_backup_enabled,omitempty"` // True if a backup copy of the added .torrent files is saved (qBittorrent ≥ 5.3, replaces export_dir)
	// undocumented
	TorrentFilesBackupDir *string `json:"torrent_files_backup_dir,omitempty"` // Folder of the .torrent files backup copies (qBittorrent ≥ 5.3)
	// undocumented
	TorrentFilesFinishedBackupDirEnabled *bool `json:"torrent_files_finished_backup_dir_enabled,omitempty"` // True if the backup copies are moved to TorrentFilesFinishedBackupDir once the torrent is finished (qBittorrent ≥ 5.3, replaces export_dir_fin)
	// undocumented
	TorrentFilesFinishedBackupDir *string `json:"torrent_files_finished_backup_dir,omitempty"` // Folder of the backup copies of the finished torrents (qBittorrent ≥ 5.3)
	// undocumented
	RemoveTorrentFileBackup *bool           `json:"remove_torrent_file_backup,omitempty"` // True if the .torrent file backup is deleted when the torrent is removed (qBittorrent ≥ 5.3)
	ScanDirs                *map[string]any `json:"scan_dirs,omitempty"`                  // Directories to watch for torrent files (deprecated by the server). Keys are absolute paths (an empty or relative one is ignored), values are 0 (download to the monitored folder), 1 (download to the default save path) or a destination path; 1 (like any number but 0) only applies to a folder not watched yet: a folder already watched keeps its setting (send 0 or a path to change it). The folders absent from the map are no longer watched. A pointer so that an empty map (sent as {}) removes every watched folder, while nil leaves them unchanged (a pointer to a nil map is sent as null, which removes every watched folder too)
	ExportDir               *string         `json:"export_dir,omitempty"`                 // Path to directory to copy .torrent files to. Slashes are used as path separators (qBittorrent ≤ 5.2, see TorrentFilesBackupDir)
	ExportDirFin            *string         `json:"export_dir_fin,omitempty"`             // Path to directory to copy .torrent files of completed downloads to. Slashes are used as path separators (qBittorrent ≤ 5.2, see TorrentFilesFinishedBackupDir)
	// undocumented
	ExcludedFileNamesEnabled *bool `json:"excluded_file_names_enabled,omitempty"` // True if the files matching ExcludedFileNames are not downloaded
	// undocumented
	ExcludedFileNames       *string `json:"excluded_file_names,omitempty"`       // Newline-separated list of file name patterns excluded from download
	MailNotificationEnabled *bool   `json:"mail_notification_enabled,omitempty"` // True if e-mail notification should be enabled
	MailNotificationSender  *string `json:"mail_notification_sender,omitempty"`  // e-mail where notifications should originate from
	MailNotificationEmail   *string `json:"mail_notification_email,omitempty"`   // e-mail to send notifications to
	MailNotificationSMTP    *string `json:"mail_notification_smtp,omitempty"`    // smtp server for e-mail notifications
	// undocumented
	MailNotificationEncryptionType *SMTPEncryptionType `json:"mail_notification_encryption_type,omitempty"` // Encryption of the smtp connection (qBittorrent ≥ 5.3, replaces mail_notification_ssl_enabled)
	MailNotificationSSLEnabled     *bool               `json:"mail_notification_ssl_enabled,omitempty"`     // True if smtp server requires SSL connection (qBittorrent ≤ 5.2, see MailNotificationEncryptionType)
	MailNotificationAuthEnabled    *bool               `json:"mail_notification_auth_enabled,omitempty"`    // True if smtp server requires authentication
	MailNotificationUsername       *string             `json:"mail_notification_username,omitempty"`        // Username for smtp authentication
	MailNotificationPassword       *string             `json:"mail_notification_password,omitempty"`        // Password for smtp authentication
	// undocumented
	AutorunOnTorrentAddedEnabled *bool `json:"autorun_on_torrent_added_enabled,omitempty"` // True if an external program should be run when a torrent is added
	// undocumented
	AutorunOnTorrentAddedProgram *string `json:"autorun_on_torrent_added_program,omitempty"` // Program to run if AutorunOnTorrentAddedEnabled is enabled (same placeholders as AutorunProgram; qBittorrent ≥ 5.1.2 trims it)
	AutorunEnabled               *bool   `json:"autorun_enabled,omitempty"`                  // True if external program should be run after torrent has finished downloading
	AutorunProgram               *string `json:"autorun_program,omitempty"`                  // Program path/name/arguments to run if AutorunEnabled is enabled; path is separated by slashes; you can use %f and %n arguments, which will be expanded by qBittorrent as path_to_torrent_file and torrent_name (from the GUI; not the .torrent file name) respectively (qBittorrent ≥ 5.1.2 trims it)

	/* Connection */
	ListenPort *int `json:"listen_port,omitempty"` // Port for incoming connections
	// undocumented
	SSLEnabled *bool `json:"ssl_enabled,omitempty"` // True if SSL torrents are supported (dedicated listening port SSLListenPort)
	// undocumented
	SSLListenPort        *int  `json:"ssl_listen_port,omitempty"`         // Listening port of the SSL torrents
	RandomPort           *bool `json:"random_port,omitempty"`             // True if the port is randomly selected (deprecated by the server: true when ListenPort is 0)
	UPnP                 *bool `json:"upnp,omitempty"`                    // True if UPnP/NAT-PMP is enabled
	MaxConnec            *int  `json:"max_connec,omitempty"`              // Maximum global number of simultaneous connections (-1 if unlimited)
	MaxConnecPerTorrent  *int  `json:"max_connec_per_torrent,omitempty"`  // Maximum number of simultaneous connections per torrent (-1 if unlimited)
	MaxUploads           *int  `json:"max_uploads,omitempty"`             // Maximum number of upload slots (-1 if unlimited)
	MaxUploadsPerTorrent *int  `json:"max_uploads_per_torrent,omitempty"` // Maximum number of upload slots per torrent (-1 if unlimited)
	// undocumented
	I2PEnabled *bool `json:"i2p_enabled,omitempty"` // True if the I2P network is enabled
	// undocumented
	I2PAddress *string `json:"i2p_address,omitempty"` // Address of the I2P SAM bridge
	// undocumented
	I2PPort *int `json:"i2p_port,omitempty"` // Port of the I2P SAM bridge
	// undocumented
	I2PMixedMode *bool `json:"i2p_mixed_mode,omitempty"` // True if I2P torrents may also connect to regular (non I2P) peers
	// undocumented
	I2PPeXEnabled *bool `json:"i2p_pex_enabled,omitempty"` // True if Peer Exchange is enabled for I2P torrents (qBittorrent ≥ 5.3)
	// undocumented
	I2PInboundQuantity *int `json:"i2p_inbound_quantity,omitempty"` // Number of I2P inbound tunnels
	// undocumented
	I2POutboundQuantity *int `json:"i2p_outbound_quantity,omitempty"` // Number of I2P outbound tunnels
	// undocumented
	I2PInboundLength *int `json:"i2p_inbound_length,omitempty"` // Length (hops) of the I2P inbound tunnels
	// undocumented
	I2POutboundLength *int `json:"i2p_outbound_length,omitempty"` // Length (hops) of the I2P outbound tunnels
	// undocumented
	I2PInboundLengthVariance *int `json:"i2p_inbound_length_variance,omitempty"` // Random variance (hops) of the I2P inbound tunnels length (qBittorrent ≥ 5.3)
	// undocumented
	I2POutboundLengthVariance *int       `json:"i2p_outbound_length_variance,omitempty"` // Random variance (hops) of the I2P outbound tunnels length (qBittorrent ≥ 5.3)
	ProxyType                 *ProxyType `json:"proxy_type,omitempty"`                   // Proxy usage
	ProxyIP                   *string    `json:"proxy_ip,omitempty"`                     // Proxy IP address or domain name
	ProxyPort                 *int       `json:"proxy_port,omitempty"`                   // Proxy port (the server keeps the value modulo 65536)
	ProxyAuthEnabled          *bool      `json:"proxy_auth_enabled,omitempty"`           // True proxy requires authentication; doesn't apply to SOCKS4 proxies
	ProxyUsername             *string    `json:"proxy_username,omitempty"`               // Username for proxy authentication
	ProxyPassword             *string    `json:"proxy_password,omitempty"`               // Password for proxy authentication
	// undocumented
	ProxyHostnameLookup *bool `json:"proxy_hostname_lookup,omitempty"` // True if host names are resolved through the proxy
	// undocumented
	ProxyBittorrent      *bool `json:"proxy_bittorrent,omitempty"`       // True if the proxy is used for BitTorrent purposes
	ProxyPeerConnections *bool `json:"proxy_peer_connections,omitempty"` // True if peer and web seed connections should be proxified
	// undocumented
	ProxyRSS *bool `json:"proxy_rss,omitempty"` // True if the proxy is used for RSS purposes
	// undocumented
	ProxyMisc        *bool   `json:"proxy_misc,omitempty"`         // True if the proxy is used for general purposes
	IPFilterEnabled  *bool   `json:"ip_filter_enabled,omitempty"`  // True if external IP filter should be enabled
	IPFilterPath     *string `json:"ip_filter_path,omitempty"`     // Path to IP filter file (.dat, .p2p, .p2b files are supported); path is separated by slashes
	IPFilterTrackers *bool   `json:"ip_filter_trackers,omitempty"` // True if IP filters are applied to trackers
	BannedIPs        *string `json:"banned_IPs,omitempty"`         // Newline-separated list of banned IP addresses: the server drops the invalid entries and stores the others in canonical form, sorted and without duplicates; qBittorrent ≥ 5.3 also accepts ranges ("first - last" or CIDR), stored as "first - last"

	/* Speed */
	DlLimit            *int                `json:"dl_limit,omitempty"`            // Global download speed limit in bytes/s (the wiki wrongly says KiB/s); 0 means no limit. Stored in whole KiB/s: a value ≤ 0 is no limit, 1 to 1024 becomes 1024, a larger one is truncated to a multiple of 1024; a value above 2147483647 wraps (32 bits int)
	UpLimit            *int                `json:"up_limit,omitempty"`            // Global upload speed limit in bytes/s (the wiki wrongly says KiB/s); 0 means no limit. Stored in whole KiB/s, as DlLimit
	AltDlLimit         *int                `json:"alt_dl_limit,omitempty"`        // Alternative global download speed limit in bytes/s (the wiki wrongly says KiB/s); 0 means no limit. Stored in whole KiB/s, as DlLimit
	AltUpLimit         *int                `json:"alt_up_limit,omitempty"`        // Alternative global upload speed limit in bytes/s (the wiki wrongly says KiB/s); 0 means no limit. Stored in whole KiB/s, as DlLimit
	BitTorrentProtocol *BitTorrentProtocol `json:"bittorrent_protocol,omitempty"` // Bittorrent Protocol to use
	LimitUTPRate       *bool               `json:"limit_utp_rate,omitempty"`      // True if [du]l_limit should be applied to uTP connections
	LimitTCPOverhead   *bool               `json:"limit_tcp_overhead,omitempty"`  // True if [du]l_limit should be applied to estimated TCP overhead (service data: e.g. packet headers)
	LimitLanPeers      *bool               `json:"limit_lan_peers,omitempty"`     // True if [du]l_limit should be applied to peers on the LAN
	SchedulerEnabled   *bool               `json:"scheduler_enabled,omitempty"`   // True if alternative limits should be applied according to schedule
	ScheduleFromHour   *int                `json:"schedule_from_hour,omitempty"`  // Scheduler starting hour (only applied together with ScheduleFromMin)
	ScheduleFromMin    *int                `json:"schedule_from_min,omitempty"`   // Scheduler starting minute (only applied together with ScheduleFromHour)
	ScheduleToHour     *int                `json:"schedule_to_hour,omitempty"`    // Scheduler ending hour (only applied together with ScheduleToMin)
	ScheduleToMin      *int                `json:"schedule_to_min,omitempty"`     // Scheduler ending minute (only applied together with ScheduleToHour)
	SchedulerDays      *SchedulerDays      `json:"scheduler_days,omitempty"`      // Scheduler days

	/* BitTorrent */
	DHT           *bool           `json:"dht,omitempty"`            // True if DHT is enabled
	PeX           *bool           `json:"pex,omitempty"`            // True if PeX is enabled
	LSD           *bool           `json:"lsd,omitempty"`            // True if LSD is enabled
	Encryption    *EncryptionMode `json:"encryption,omitempty"`     // Transmission encryption usage
	AnonymousMode *bool           `json:"anonymous_mode,omitempty"` // If true anonymous mode will be enabled; read more at https://github.com/qbittorrent/qBittorrent/wiki/Anonymous-Mode
	// undocumented
	MaxActiveCheckingTorrents  *int     `json:"max_active_checking_torrents,omitempty"`   // Maximum number of torrents checked simultaneously
	QueueingEnabled            *bool    `json:"queueing_enabled,omitempty"`               // True if torrent queuing is enabled
	MaxActiveDownloads         *int     `json:"max_active_downloads,omitempty"`           // Maximum number of active simultaneous downloads (-1 if unlimited)
	MaxActiveTorrents          *int     `json:"max_active_torrents,omitempty"`            // Maximum number of active simultaneous downloads and uploads (-1 if unlimited)
	MaxActiveUploads           *int     `json:"max_active_uploads,omitempty"`             // Maximum number of active simultaneous uploads (-1 if unlimited)
	DontCountSlowTorrents      *bool    `json:"dont_count_slow_torrents,omitempty"`       // If true torrents w/o any activity (stalled ones) will not be counted towards max_active_* limits; see https://www.libtorrent.org/reference-Settings.html#dont_count_slow_torrents for more information
	SlowTorrentDlRateThreshold *int     `json:"slow_torrent_dl_rate_threshold,omitempty"` // Download rate in KiB/s for a torrent to be considered "slow"
	SlowTorrentUlRateThreshold *int     `json:"slow_torrent_ul_rate_threshold,omitempty"` // Upload rate in KiB/s for a torrent to be considered "slow"
	SlowTorrentInactiveTimer   *int     `json:"slow_torrent_inactive_timer,omitempty"`    // Seconds a torrent should be inactive before considered "slow"
	MaxRatioEnabled            *bool    `json:"max_ratio_enabled,omitempty"`              // True if share ratio limit is enabled (see SetApplicationPreferences for how it combines with MaxRatio)
	MaxRatio                   *float64 `json:"max_ratio,omitempty"`                      // Global share ratio limit (-1 if disabled)
	MaxSeedingTimeEnabled      *bool    `json:"max_seeding_time_enabled,omitempty"`       // True enables max seeding time (see SetApplicationPreferences for how it combines with MaxSeedingTime)
	MaxSeedingTime             *int     `json:"max_seeding_time,omitempty"`               // Global seeding time limit in minutes (-1 if disabled)
	// undocumented
	MaxInactiveSeedingTimeEnabled *bool `json:"max_inactive_seeding_time_enabled,omitempty"` // True enables max inactive seeding time (see SetApplicationPreferences for how it combines with MaxInactiveSeedingTime)
	// undocumented
	MaxInactiveSeedingTime *int `json:"max_inactive_seeding_time,omitempty"` // Global inactive seeding time limit in minutes (-1 if disabled)
	// undocumented
	ShareLimitsMode    *ShareLimitsMode `json:"share_limits_mode,omitempty"`    // How the global share limits combine (qBittorrent ≥ 5.3)
	MaxRatioAct        *MaxRatioAction  `json:"max_ratio_act,omitempty"`        // Action performed when a torrent reaches a global share limit
	AddTrackersEnabled *bool            `json:"add_trackers_enabled,omitempty"` // Enable automatic adding of trackers to new torrents
	AddTrackers        *string          `json:"add_trackers,omitempty"`         // Newline-separated list of trackers to add to new torrents
	// undocumented
	AddTrackersFromURLEnabled *bool `json:"add_trackers_from_url_enabled,omitempty"` // True if the trackers listed at AddTrackersURL are added to new torrents (qBittorrent ≥ 5.1)
	// undocumented
	AddTrackersURL *string `json:"add_trackers_url,omitempty"` // URL of a tracker list to add to new torrents (qBittorrent ≥ 5.1)
	// undocumented
	AddTrackersURLList *string `json:"add_trackers_url_list,omitempty"` // Newline-separated trackers last downloaded from AddTrackersURL (qBittorrent ≥ 5.1, read-only: ignored when setting)

	/* WebUI */
	WebUIDomainList                  *string `json:"web_ui_domain_list,omitempty"`                   // Semicolon-separated list of domains to accept when performing Host header validation
	WebUIAddress                     *string `json:"web_ui_address,omitempty"`                       // IP address to use for the WebUI
	WebUIPort                        *int    `json:"web_ui_port,omitempty"`                          // WebUI port (the server keeps the value modulo 65536)
	WebUIUPnP                        *bool   `json:"web_ui_upnp,omitempty"`                          // True if UPnP is used for the WebUI port
	UseHTTPS                         *bool   `json:"use_https,omitempty"`                            // True if WebUI HTTPS access is enabled
	WebUIHTTPSCertPath               *string `json:"web_ui_https_cert_path,omitempty"`               // Path to SSL certificate
	WebUIHTTPSKeyPath                *string `json:"web_ui_https_key_path,omitempty"`                // Path to SSL keyfile
	WebUIUsername                    *string `json:"web_ui_username,omitempty"`                      // WebUI username (at least 3 characters, without ":"). Changing it does not change the Auth of the Client: its next login is rejected (ErrCredentialsRejected)
	WebUIPassword                    *string `json:"web_ui_password,omitempty"`                      // Plaintext WebUI password (at least 6 characters), write-only (never sent by the server). Changing it does not change the Auth of the Client: its next login is rejected (ErrCredentialsRejected)
	BypassLocalAuth                  *bool   `json:"bypass_local_auth,omitempty"`                    // True if authentication challenge for loopback address (127.0.0.1) should be disabled
	BypassAuthSubnetWhitelistEnabled *bool   `json:"bypass_auth_subnet_whitelist_enabled,omitempty"` // True if webui authentication should be bypassed for clients whose ip resides within (at least) one of the subnets on the whitelist
	BypassAuthSubnetWhitelist        *string `json:"bypass_auth_subnet_whitelist,omitempty"`         // (White)list of ipv4/ipv6 subnets for which webui authentication should be bypassed: newline-separated when sent by the server, newlines and commas are both accepted when setting
	WebUIMaxAuthFailCount            *int    `json:"web_ui_max_auth_fail_count,omitempty"`           // Maximum number of authentication failures before WebUI access ban
	WebUIBanDuration                 *int    `json:"web_ui_ban_duration,omitempty"`                  // WebUI access ban duration in seconds
	WebUISessionTimeout              *int    `json:"web_ui_session_timeout,omitempty"`               // Seconds until WebUI is automatically signed off
	// undocumented
	WebUISessionsCountLimit *int `json:"web_ui_sessions_count_limit,omitempty"` // Maximum number of simultaneous WebUI sessions (qBittorrent ≥ 5.3)
	// undocumented
	WebUIAPIKey                        *string `json:"web_ui_api_key,omitempty"`                         // WebUI API key, empty if none (qBittorrent ≥ 5.2, read-only: ignored when setting). This is a secret.
	AlternativeWebUIEnabled            *bool   `json:"alternative_webui_enabled,omitempty"`              // True if an alternative WebUI should be used
	AlternativeWebUIPath               *string `json:"alternative_webui_path,omitempty"`                 // File path to the alternative WebUI
	WebUIClickjackingProtectionEnabled *bool   `json:"web_ui_clickjacking_protection_enabled,omitempty"` // True if WebUI clickjacking protection is enabled
	WebUICSRFProtectionEnabled         *bool   `json:"web_ui_csrf_protection_enabled,omitempty"`         // True if WebUI CSRF protection is enabled
	WebUISecureCookieEnabled           *bool   `json:"web_ui_secure_cookie_enabled,omitempty"`           // True if WebUI cookie Secure flag is enabled
	WebUIHostHeaderValidationEnabled   *bool   `json:"web_ui_host_header_validation_enabled,omitempty"`  // True if WebUI host header validation is enabled
	WebUIUseCustomHTTPHeadersEnabled   *bool   `json:"web_ui_use_custom_http_headers_enabled,omitempty"` // Enable custom http headers
	WebUICustomHTTPHeaders             *string `json:"web_ui_custom_http_headers,omitempty"`             // Newline-separated list of custom http headers
	// undocumented
	WebUIReverseProxyEnabled *bool `json:"web_ui_reverse_proxy_enabled,omitempty"` // True if reverse proxy support is enabled
	// undocumented
	WebUIReverseProxiesList *string        `json:"web_ui_reverse_proxies_list,omitempty"` // Semicolon-separated list of trusted reverse proxies
	DynDNSEnabled           *bool          `json:"dyndns_enabled,omitempty"`              // True if server DNS should be updated dynamically
	DynDNSService           *DynDNSService `json:"dyndns_service,omitempty"`              // DynDNS service to use
	DynDNSUsername          *string        `json:"dyndns_username,omitempty"`             // Username for DDNS service
	DynDNSPassword          *string        `json:"dyndns_password,omitempty"`             // Password for DDNS service
	DynDNSDomain            *string        `json:"dyndns_domain,omitempty"`               // Your DDNS domain name

	/* RSS */
	RSSRefreshInterval *int `json:"rss_refresh_interval,omitempty"` // RSS feeds refresh interval in minutes
	// undocumented
	RSSFetchDelay                   *int64  `json:"rss_fetch_delay,omitempty"`                     // Delay between two fetches of the same RSS host in seconds
	RSSMaxArticlesPerFeed           *int    `json:"rss_max_articles_per_feed,omitempty"`           // Max stored articles per RSS feed
	RSSProcessingEnabled            *bool   `json:"rss_processing_enabled,omitempty"`              // Enable processing of RSS feeds
	RSSAutoDownloadingEnabled       *bool   `json:"rss_auto_downloading_enabled,omitempty"`        // Enable auto-downloading of torrents from the RSS feeds
	RSSDownloadRepackProperEpisodes *bool   `json:"rss_download_repack_proper_episodes,omitempty"` // Enable downloading of repack/proper Episodes
	RSSSmartEpisodeFilters          *string `json:"rss_smart_episode_filters,omitempty"`           // Newline-separated list of RSS Smart Episode Filters

	/* Advanced: qBittorrent */
	// undocumented
	ResumeDataStorageType *ResumeDataStorageType `json:"resume_data_storage_type,omitempty"` // Storage of the resume data (applied on restart)
	// undocumented
	TorrentContentRemoveOption *TorrentContentRemoveOption `json:"torrent_content_remove_option,omitempty"` // What happens to the content files deleted with a torrent
	// undocumented
	MemoryWorkingSetLimit   *int    `json:"memory_working_set_limit,omitempty"`  // Physical memory (RAM) usage limit in MiB, only applied by the servers built with libtorrent 2: enforced on Windows, set as a resident memory limit on the other systems but macOS and (qBittorrent ≥ 5.2) Linux, where it has no effect anyway
	CurrentNetworkInterface *string `json:"current_network_interface,omitempty"` // Network interface to bind to (identifier, empty for any interface)
	// undocumented
	CurrentInterfaceName    *string `json:"current_interface_name,omitempty"`    // Name of CurrentNetworkInterface (read-only: ignored when setting)
	CurrentInterfaceAddress *string `json:"current_interface_address,omitempty"` // IP Address to bind to. Empty String means All addresses (the server stores an invalid address as an empty string)
	SaveResumeDataInterval  *int    `json:"save_resume_data_interval,omitempty"` // Save resume data interval in minutes
	// undocumented
	SaveStatisticsInterval *int `json:"save_statistics_interval,omitempty"` // Save statistics interval in minutes (qBittorrent ≥ 5.1)
	// undocumented
	TorrentFileSizeLimit *int64 `json:"torrent_file_size_limit,omitempty"` // Maximum size of a .torrent file in bytes
	// undocumented
	ConfirmTorrentRecheck    *bool `json:"confirm_torrent_recheck,omitempty"`    // True if a confirmation is asked before rechecking torrents (qBittorrent ≥ 5.1)
	RecheckCompletedTorrents *bool `json:"recheck_completed_torrents,omitempty"` // True rechecks torrents on completion
	// undocumented
	AppInstanceName *string `json:"app_instance_name,omitempty"` // Custom application instance name (shown in the WebUI title)
	// undocumented
	RefreshInterval *int `json:"refresh_interval,omitempty"` // Transfer list refresh interval in milliseconds
	// undocumented
	ResolvePeerHostNames *bool `json:"resolve_peer_host_names,omitempty"` // True resolves peer host names (qBittorrent ≥ 5.2)
	ResolvePeerCountries *bool `json:"resolve_peer_countries,omitempty"`  // True resolves peer countries
	// undocumented
	ConfirmRemoveAllTags *bool `json:"confirm_remove_all_tags,omitempty"` // True if a confirmation is asked before removing all tags (qBittorrent ≥ 5.3)
	// undocumented
	ConfirmRemoveTrackerFromAllTorrents *bool `json:"confirm_remove_tracker_from_all_torrents,omitempty"` // True if a confirmation is asked before removing a tracker from all torrents (qBittorrent ≥ 5.3)
	// undocumented
	ReannounceWhenAddressChanged *bool `json:"reannounce_when_address_changed,omitempty"` // True reannounces to all trackers when the IP address or port changes
	EnableEmbeddedTracker        *bool `json:"enable_embedded_tracker,omitempty"`         // True enables embedded tracker
	EmbeddedTrackerPort          *int  `json:"embedded_tracker_port,omitempty"`           // Port used for embedded tracker
	// undocumented
	EmbeddedTrackerPortForwarding *bool `json:"embedded_tracker_port_forwarding,omitempty"` // True forwards the embedded tracker port with UPnP/NAT-PMP
	// undocumented
	MarkOfTheWeb *bool `json:"mark_of_the_web,omitempty"` // True marks the downloaded files with the Mark-of-the-Web (only applied on Windows and macOS)
	// undocumented
	IgnoreSSLErrors *bool `json:"ignore_ssl_errors,omitempty"` // True ignores the SSL errors of the HTTP downloads (qBittorrent ≥ 5.0.1)
	// undocumented
	PythonExecutablePath *string `json:"python_executable_path,omitempty"` // Path of the Python executable used by the search engine (empty for auto detection)
	// undocumented
	StartPaused *bool `json:"start_paused,omitempty"` // True starts the BitTorrent session paused (qBittorrent ≥ 5.3)
	// undocumented
	ShutdownTimeout *int `json:"shutdown_timeout,omitempty"` // Maximum time to wait for the session to shut down in seconds, -1 for no limit (qBittorrent ≥ 5.3, a value below -1 is ignored)

	/* Advanced: libtorrent */
	// undocumented
	BdecodeDepthLimit *int `json:"bdecode_depth_limit,omitempty"` // Maximum nesting depth of a bdecoded .torrent file
	// undocumented
	BdecodeTokenLimit *int `json:"bdecode_token_limit,omitempty"` // Maximum number of tokens of a bdecoded .torrent file
	AsyncIOThreads    *int `json:"async_io_threads,omitempty"`    // Number of asynchronous I/O threads
	// undocumented
	HashingThreads    *int `json:"hashing_threads,omitempty"`     // Number of piece hashing threads (only applied by the servers built with libtorrent 2; libtorrent 1.2 builds store it but ignore it)
	FilePoolSize      *int `json:"file_pool_size,omitempty"`      // Maximum number of simultaneously open files
	CheckingMemoryUse *int `json:"checking_memory_use,omitempty"` // Outstanding memory when checking torrents in MiB
	DiskCache         *int `json:"disk_cache,omitempty"`          // Disk cache used in MiB (-1 for automatic, only applied with libtorrent 1.2)
	DiskCacheTTL      *int `json:"disk_cache_ttl,omitempty"`      // Disk cache expiry interval in seconds (only applied with libtorrent 1.2)
	// undocumented
	DiskQueueSize *int64 `json:"disk_queue_size,omitempty"` // Maximum outstanding disk write bytes before the peers are throttled (bytes)
	// undocumented
	DiskIOType *DiskIOType `json:"disk_io_type,omitempty"` // Disk I/O backend (applied on restart, libtorrent ≥ 2.0)
	// undocumented
	DiskIOReadMode *DiskIOReadMode `json:"disk_io_read_mode,omitempty"` // Disk I/O read mode
	// undocumented
	DiskIOWriteMode           *DiskIOWriteMode `json:"disk_io_write_mode,omitempty"`           // Disk I/O write mode
	EnableCoalesceReadWrite   *bool            `json:"enable_coalesce_read_write,omitempty"`   // True enables coalesce reads & writes (only applied with libtorrent 1.2)
	EnablePieceExtentAffinity *bool            `json:"enable_piece_extent_affinity,omitempty"` // True if the advanced libtorrent option https://www.libtorrent.org/reference-Settings.html#piece_extent_affinity is enabled
	EnableUploadSuggestions   *bool            `json:"enable_upload_suggestions,omitempty"`    // True enables sending of upload piece suggestions
	SendBufferWatermark       *int             `json:"send_buffer_watermark,omitempty"`        // Send buffer watermark in KiB
	SendBufferLowWatermark    *int             `json:"send_buffer_low_watermark,omitempty"`    // Send buffer low watermark in KiB
	SendBufferWatermarkFactor *int             `json:"send_buffer_watermark_factor,omitempty"` // Send buffer watermark factor in percent
	// undocumented
	ConnectionSpeed *int `json:"connection_speed,omitempty"` // Maximum number of outgoing connection attempts per second
	// undocumented
	SeedingOutgoingConnections *bool `json:"seeding_outgoing_connections,omitempty"` // True allows outgoing connections while seeding (qBittorrent ≥ 5.3)
	// undocumented
	SocketSendBufferSize *int `json:"socket_send_buffer_size,omitempty"` // Socket send buffer size in bytes (0 for the system default)
	// undocumented
	SocketReceiveBufferSize *int `json:"socket_receive_buffer_size,omitempty"` // Socket receive buffer size in bytes (0 for the system default)
	SocketBacklogSize       *int `json:"socket_backlog_size,omitempty"`        // Socket listen backlog size (number of pending connections)
	OutgoingPortsMin        *int `json:"outgoing_ports_min,omitempty"`         // Minimal outgoing port (0: Disabled)
	OutgoingPortsMax        *int `json:"outgoing_ports_max,omitempty"`         // Maximal outgoing port (0: Disabled)
	UPnPLeaseDuration       *int `json:"upnp_lease_duration,omitempty"`        // UPnP lease duration in seconds (0: Permanent lease)
	// undocumented
	PeerTOS         *int             `json:"peer_tos,omitempty"`           // DSCP value (type of service) of the peer connections packets
	UTPTCPMixedMode *UTPTCPMixedMode `json:"utp_tcp_mixed_mode,omitempty"` // μTP-TCP mixed mode algorithm
	// undocumented
	HostnameCacheTTL *int `json:"hostname_cache_ttl,omitempty"` // Host name resolver cache TTL in seconds (qBittorrent ≥ 5.2)
	// undocumented
	IDNSupportEnabled                *bool `json:"idn_support_enabled,omitempty"`                   // True enables internationalized domain names support
	EnableMultiConnectionsFromSameIP *bool `json:"enable_multi_connections_from_same_ip,omitempty"` // True allows multiple connections from the same IP address
	// undocumented
	EnableMultiConnectionsFromSamePeerID *bool `json:"enable_multi_connections_from_same_peer_id,omitempty"` // True allows multiple connections from the same peer ID (qBittorrent ≥ 5.3)
	// undocumented
	ValidateHTTPSTrackerCertificate *bool `json:"validate_https_tracker_certificate,omitempty"` // True validates the certificates of the HTTPS trackers
	// undocumented
	SSRFMitigation *bool `json:"ssrf_mitigation,omitempty"` // True enables the server-side request forgery mitigation
	// undocumented
	BlockPeersOnPrivilegedPorts *bool                   `json:"block_peers_on_privileged_ports,omitempty"` // True disallows connections to peers on privileged ports
	UploadSlotsBehavior         *UploadSlotsBehavior    `json:"upload_slots_behavior,omitempty"`           // Upload slots behavior used
	UploadChokingAlgorithm      *UploadChokingAlgorithm `json:"upload_choking_algorithm,omitempty"`        // Upload choking algorithm used
	AnnounceToAllTrackers       *bool                   `json:"announce_to_all_trackers,omitempty"`        // True always announce to all trackers in a tier
	AnnounceToAllTiers          *bool                   `json:"announce_to_all_tiers,omitempty"`           // True always announce to all tiers
	AnnounceIP                  *string                 `json:"announce_ip,omitempty"`                     // IP address reported to trackers. Empty string means automatic detection (the server stores an invalid address as an empty string)
	// undocumented
	AnnouncePort *int `json:"announce_port,omitempty"` // Port reported to trackers, 0 for the listening port (qBittorrent ≥ 5.1)
	// undocumented
	MaxConcurrentHTTPAnnounces *int `json:"max_concurrent_http_announces,omitempty"` // Maximum number of concurrent HTTP announces
	StopTrackerTimeout         *int `json:"stop_tracker_timeout,omitempty"`          // Timeout in seconds for a stopped announce request to trackers
	// undocumented
	PeerTurnover *int `json:"peer_turnover,omitempty"` // Percentage of the peers disconnected at each turnover
	// undocumented
	PeerTurnoverCutoff *int `json:"peer_turnover_cutoff,omitempty"` // Peer turnover is applied when the number of peers exceeds this percentage of the connections limit
	// undocumented
	PeerTurnoverInterval *int `json:"peer_turnover_interval,omitempty"` // Peer turnover interval in seconds
	// undocumented
	RequestQueueSize *int `json:"request_queue_size,omitempty"` // Maximum number of outstanding requests to a single peer
	// undocumented
	MaxOutstandingBlockRequests *int `json:"max_outstanding_block_requests,omitempty"` // Maximum number of outstanding requests from a single peer (qBittorrent ≥ 5.3)
	// undocumented
	DHTBootstrapNodes *string `json:"dht_bootstrap_nodes,omitempty"` // Comma-separated host:port list of the DHT bootstrap nodes (empty for the default nodes)
	// undocumented
	WebTorrentSTUNServer *string `json:"webtorrent_stun_server,omitempty"` // STUN server used for WebTorrent NAT traversal (qBittorrent ≥ 5.3)
}

// preferencesSecretKeys are the preferences holding a credential: String and GoString never print them.
var preferencesSecretKeys = []string{
	"web_ui_password",            // WebUIPassword
	"web_ui_api_key",             // WebUIAPIKey
	"proxy_password",             // ProxyPassword
	"mail_notification_password", // MailNotificationPassword
	"dyndns_password",            // DynDNSPassword
}

// getMap returns the preferences that are set as a map of their JSON keys, the credentials redacted. It
// fails for the values the JSON encoding refuses (a NaN or infinite MaxRatio, unsupported ScanDirs values).
func (ap ApplicationPreferences) getMap() (data map[string]any, err error) {
	payload, err := json.Marshal(ap)
	if err != nil {
		err = fmt.Errorf("encoding the preferences failed: %w", err)
		return
	}
	if err = json.Unmarshal(payload, &data); err != nil {
		err = fmt.Errorf("decoding the encoded preferences failed: %w", err)
		return
	}
	for _, key := range preferencesSecretKeys {
		if value, set := data[key]; set && value != "" {
			data[key] = redactedValue
		}
	}
	return
}

// printMap prints the map of getMap with format, or a placeholder carrying the error when it fails.
func (ap ApplicationPreferences) printMap(format string) string {
	data, err := ap.getMap()
	if err != nil {
		return fmt.Sprintf("qbtapi.ApplicationPreferences{unprintable: %v}", err)
	}
	return fmt.Sprintf(format, data)
}

// String prints the preferences that are set (non nil fields) as a map of their JSON keys. The credentials
// (WebUIPassword, WebUIAPIKey, ProxyPassword, MailNotificationPassword, DynDNSPassword) are printed as
// "[redacted]" when not empty. Preferences the JSON encoding refuses (e.g. a NaN MaxRatio, which
// SetApplicationPreferences refuses too) print a placeholder carrying the error.
func (ap ApplicationPreferences) String() string {
	return ap.printMap("%v")
}

// GoString prints the preferences that are set (non nil fields) as a map of their JSON keys (%#v), the
// credentials redacted as by String.
func (ap ApplicationPreferences) GoString() string {
	return ap.printMap("%+v")
}

// Format implements fmt.Formatter: every verb prints the redacted map of String (%#v the one of GoString), so
// that no verb prints the credentials by reflection.
func (ap ApplicationPreferences) Format(state fmt.State, verb rune) {
	formatRedacted(state, verb, ap.String(), ap.GoString())
}

/*
	Preferences enums
	(values from the qBittorrent sources: preferences.h, session.h, torrentfileguard.h, proxytype.h,
	smtpencryptiontype.h, torrentcontentremoveoption.h and sharelimits.h)
*/

// TorrentFileAutoDeleteMode controls the deletion of the .torrent files once added.
type TorrentFileAutoDeleteMode uint8

const (
	TorrentFileAutoDeleteNever   TorrentFileAutoDeleteMode = 0 // Never delete the .torrent files
	TorrentFileAutoDeleteIfAdded TorrentFileAutoDeleteMode = 1 // Delete the .torrent file once the torrent is added
	TorrentFileAutoDeleteAlways  TorrentFileAutoDeleteMode = 2 // Delete the .torrent file even if adding the torrent failed or was cancelled
)

// String returns a human readable description of the value.
func (m TorrentFileAutoDeleteMode) String() string {
	switch m {
	case TorrentFileAutoDeleteNever:
		return "Never"
	case TorrentFileAutoDeleteIfAdded:
		return "If added"
	case TorrentFileAutoDeleteAlways:
		return "Always"
	default:
		return unknownEnumString(int64(m))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (m TorrentFileAutoDeleteMode) Ptr() *TorrentFileAutoDeleteMode {
	return &m
}

// SchedulerDays represents the days the alternative speed limits scheduler is active.
type SchedulerDays uint8

const (
	SchedulerDaysEveryDay       SchedulerDays = 0 // Every day
	SchedulerDaysEveryWeekday   SchedulerDays = 1 // Every weekday
	SchedulerDaysEveryWeekend   SchedulerDays = 2 // Every weekend
	SchedulerDaysEveryMonday    SchedulerDays = 3 // Every Monday
	SchedulerDaysEveryTuesday   SchedulerDays = 4 // Every Tuesday
	SchedulerDaysEveryWednesday SchedulerDays = 5 // Every Wednesday
	SchedulerDaysEveryThursday  SchedulerDays = 6 // Every Thursday
	SchedulerDaysEveryFriday    SchedulerDays = 7 // Every Friday
	SchedulerDaysEverySaturday  SchedulerDays = 8 // Every Saturday
	SchedulerDaysEverySunday    SchedulerDays = 9 // Every Sunday
)

// String returns a human readable description of the value.
func (sd SchedulerDays) String() string {
	switch sd {
	case SchedulerDaysEveryDay:
		return "Every day"
	case SchedulerDaysEveryWeekday:
		return "Every weekday"
	case SchedulerDaysEveryWeekend:
		return "Every weekend"
	case SchedulerDaysEveryMonday:
		return "Every Monday"
	case SchedulerDaysEveryTuesday:
		return "Every Tuesday"
	case SchedulerDaysEveryWednesday:
		return "Every Wednesday"
	case SchedulerDaysEveryThursday:
		return "Every Thursday"
	case SchedulerDaysEveryFriday:
		return "Every Friday"
	case SchedulerDaysEverySaturday:
		return "Every Saturday"
	case SchedulerDaysEverySunday:
		return "Every Sunday"
	default:
		return unknownEnumString(int64(sd))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (sd SchedulerDays) Ptr() *SchedulerDays {
	return &sd
}

// EncryptionMode represents the encryption mode
type EncryptionMode int

const (
	EncryptionPreferred EncryptionMode = 0 // Allow both encrypted and unencrypted connections
	EncryptionForceOn   EncryptionMode = 1 // By forcing encryption on you won't be able to use unencrypted connections
	EncryptionForceOff  EncryptionMode = 2 // By forcing encryption off you won't be able to use encrypted connections
)

// String returns a human readable description of the value.
func (em EncryptionMode) String() string {
	switch em {
	case EncryptionPreferred:
		return "Prefer encryption"
	case EncryptionForceOn:
		return "Force encryption on"
	case EncryptionForceOff:
		return "Force encryption off"
	default:
		return unknownEnumString(int64(em))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (em EncryptionMode) Ptr() *EncryptionMode {
	return &em
}

// ProxyType represents the proxy type. Every qBittorrent v5 server sends and accepts the type name
// (the integer values documented in the wiki are obsolete); authentication is controlled by ProxyAuthEnabled.
type ProxyType string

const (
	ProxyTypeNone   ProxyType = "None"   // Proxy is disabled
	ProxyTypeHTTP   ProxyType = "HTTP"   // HTTP proxy
	ProxyTypeSOCKS5 ProxyType = "SOCKS5" // SOCKS5 proxy
	ProxyTypeSOCKS4 ProxyType = "SOCKS4" // SOCKS4 proxy (no authentication)
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (pt ProxyType) Ptr() *ProxyType {
	return &pt
}

// SMTPEncryptionType is the encryption of the connection to the e-mail notification smtp server (qBittorrent ≥ 5.3).
type SMTPEncryptionType string

const (
	SMTPEncryptionNone     SMTPEncryptionType = "None"     // No encryption
	SMTPEncryptionSTARTTLS SMTPEncryptionType = "STARTTLS" // Upgrade a plain connection with STARTTLS
	SMTPEncryptionSMTPS    SMTPEncryptionType = "SMTPS"    // Implicit TLS (SMTPS)
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (set SMTPEncryptionType) Ptr() *SMTPEncryptionType {
	return &set
}

// ResumeDataStorageType is the storage of the torrents resume data.
type ResumeDataStorageType string

const (
	ResumeDataStorageLegacy ResumeDataStorageType = "Legacy" // Fastresume files
	ResumeDataStorageSQLite ResumeDataStorageType = "SQLite" // SQLite database
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (rdst ResumeDataStorageType) Ptr() *ResumeDataStorageType {
	return &rdst
}

// TorrentContentRemoveOption is what happens to the content files deleted with a torrent.
type TorrentContentRemoveOption string

const (
	TorrentContentRemoveDelete      TorrentContentRemoveOption = "Delete"      // Delete the files permanently (the default since qBittorrent 5.0.1)
	TorrentContentRemoveMoveToTrash TorrentContentRemoveOption = "MoveToTrash" // Move the files to the trash (the default of qBittorrent 5.0.0); when it fails (no usable trash) the files stay, the failure only logged
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (tcro TorrentContentRemoveOption) Ptr() *TorrentContentRemoveOption {
	return &tcro
}

// DynDNSService is the dynamic DNS service.
type DynDNSService int8

const (
	DynDNSServiceNone   DynDNSService = -1 // No service (invalid configuration)
	DynDNSServiceDynDNS DynDNSService = 0  // Use DynDNS
	DynDNSServiceNoIP   DynDNSService = 1  // Use NOIP
)

// String returns a human readable description of the value.
func (d DynDNSService) String() string {
	switch d {
	case DynDNSServiceNone:
		return "None"
	case DynDNSServiceDynDNS:
		return "Use DynDNS"
	case DynDNSServiceNoIP:
		return "Use NoIP"
	default:
		return unknownEnumString(int64(d))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (d DynDNSService) Ptr() *DynDNSService {
	return &d
}

// MaxRatioAction is the action performed when a torrent reaches a global share limit (ApplicationPreferences.MaxRatioAct).
// Any other value is applied as MaxRatioActionStop by the server.
type MaxRatioAction uint8

const (
	MaxRatioActionStop               MaxRatioAction = 0 // Stop torrent
	MaxRatioActionRemove             MaxRatioAction = 1 // Remove torrent (keeping its content)
	MaxRatioActionEnableSuperSeeding MaxRatioAction = 2 // Enable super seeding for the torrent
	MaxRatioActionRemoveWithContent  MaxRatioAction = 3 // Remove torrent and its content
)

// String returns a human readable description of the value.
func (m MaxRatioAction) String() string {
	switch m {
	case MaxRatioActionStop:
		return "Stop torrent"
	case MaxRatioActionRemove:
		return "Remove torrent"
	case MaxRatioActionEnableSuperSeeding:
		return "Enable super seeding for torrent"
	case MaxRatioActionRemoveWithContent:
		return "Remove torrent and its files"
	default:
		return unknownEnumString(int64(m))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (m MaxRatioAction) Ptr() *MaxRatioAction {
	return &m
}

// BitTorrentProtocol is the BitTorrent transport protocol used.
type BitTorrentProtocol uint8

const (
	BitTorrentProtocolTCPAndUTP BitTorrentProtocol = 0 // TCP and μTP
	BitTorrentProtocolTCP       BitTorrentProtocol = 1 // TCP
	BitTorrentProtocolUTP       BitTorrentProtocol = 2 // μTP
)

// String returns a human readable description of the value.
func (b BitTorrentProtocol) String() string {
	switch b {
	case BitTorrentProtocolTCPAndUTP:
		return "TCP and μTP"
	case BitTorrentProtocolTCP:
		return "TCP"
	case BitTorrentProtocolUTP:
		return "μTP"
	default:
		return unknownEnumString(int64(b))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (b BitTorrentProtocol) Ptr() *BitTorrentProtocol {
	return &b
}

// UploadChokingAlgorithm is the seed choking algorithm.
type UploadChokingAlgorithm int

const (
	UploadChokingAlgorithmRoundRobin    UploadChokingAlgorithm = 0 // Round-robin
	UploadChokingAlgorithmFastestUpload UploadChokingAlgorithm = 1 // Fastest upload
	UploadChokingAlgorithmAntiLeech     UploadChokingAlgorithm = 2 // Anti-leech
)

// String returns a human readable description of the value.
func (u UploadChokingAlgorithm) String() string {
	switch u {
	case UploadChokingAlgorithmRoundRobin:
		return "Round-robin"
	case UploadChokingAlgorithmFastestUpload:
		return "Fastest upload"
	case UploadChokingAlgorithmAntiLeech:
		return "Anti-leech"
	default:
		return unknownEnumString(int64(u))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (u UploadChokingAlgorithm) Ptr() *UploadChokingAlgorithm {
	return &u
}

// UploadSlotsBehavior is the choking algorithm (upload slots behavior).
type UploadSlotsBehavior int

const (
	UploadSlotsBehaviorFixedSlots      UploadSlotsBehavior = 0 // Fixed slots
	UploadSlotsBehaviorUploadRateBased UploadSlotsBehavior = 1 // Upload rate based
)

// String returns a human readable description of the value.
func (u UploadSlotsBehavior) String() string {
	switch u {
	case UploadSlotsBehaviorFixedSlots:
		return "Fixed slots"
	case UploadSlotsBehaviorUploadRateBased:
		return "Upload rate based"
	default:
		return unknownEnumString(int64(u))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (u UploadSlotsBehavior) Ptr() *UploadSlotsBehavior {
	return &u
}

// UTPTCPMixedMode is the μTP-TCP mixed mode algorithm.
type UTPTCPMixedMode int

const (
	UTPTCPMixedModePreferTCP        UTPTCPMixedMode = 0 // Prefer TCP
	UTPTCPMixedModePeerProportional UTPTCPMixedMode = 1 // Peer proportional
)

// String returns a human readable description of the value.
func (u UTPTCPMixedMode) String() string {
	switch u {
	case UTPTCPMixedModePreferTCP:
		return "Prefer TCP"
	case UTPTCPMixedModePeerProportional:
		return "Peer proportional"
	default:
		return unknownEnumString(int64(u))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (u UTPTCPMixedMode) Ptr() *UTPTCPMixedMode {
	return &u
}

// DiskIOType is the libtorrent disk I/O backend (libtorrent ≥ 2.0).
type DiskIOType int

const (
	DiskIOTypeDefault           DiskIOType = 0 // Default backend (memory mapped files)
	DiskIOTypeMMap              DiskIOType = 1 // Memory mapped files
	DiskIOTypePosix             DiskIOType = 2 // POSIX-compliant
	DiskIOTypeSimplePreadPwrite DiskIOType = 3 // Simple pread/pwrite (qBittorrent ≥ 5.0.1; 5.0.0 stores it but uses the default backend)
	DiskIOTypePreadPwrite       DiskIOType = 4 // pread/pwrite (qBittorrent ≥ 5.3 built with libtorrent ≥ 2.1)
)

// String returns a human readable description of the value.
func (d DiskIOType) String() string {
	switch d {
	case DiskIOTypeDefault:
		return "Default"
	case DiskIOTypeMMap:
		return "Memory mapped files"
	case DiskIOTypePosix:
		return "POSIX-compliant"
	case DiskIOTypeSimplePreadPwrite:
		return "Simple pread/pwrite"
	case DiskIOTypePreadPwrite:
		return "pread/pwrite"
	default:
		return unknownEnumString(int64(d))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (d DiskIOType) Ptr() *DiskIOType {
	return &d
}

// DiskIOReadMode is the libtorrent disk read mode.
type DiskIOReadMode int

const (
	DiskIOReadModeDisableOSCache DiskIOReadMode = 0 // Disable OS cache
	DiskIOReadModeEnableOSCache  DiskIOReadMode = 1 // Enable OS cache
)

// String returns a human readable description of the value.
func (d DiskIOReadMode) String() string {
	switch d {
	case DiskIOReadModeDisableOSCache:
		return "Disable OS cache"
	case DiskIOReadModeEnableOSCache:
		return "Enable OS cache"
	default:
		return unknownEnumString(int64(d))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (d DiskIOReadMode) Ptr() *DiskIOReadMode {
	return &d
}

// DiskIOWriteMode is the libtorrent disk write mode.
type DiskIOWriteMode int

const (
	DiskIOWriteModeDisableOSCache DiskIOWriteMode = 0 // Disable OS cache
	DiskIOWriteModeEnableOSCache  DiskIOWriteMode = 1 // Enable OS cache
	DiskIOWriteModeWriteThrough   DiskIOWriteMode = 2 // Write-through (libtorrent ≥ 2.0)
)

// String returns a human readable description of the value.
func (d DiskIOWriteMode) String() string {
	switch d {
	case DiskIOWriteModeDisableOSCache:
		return "Disable OS cache"
	case DiskIOWriteModeEnableOSCache:
		return "Enable OS cache"
	case DiskIOWriteModeWriteThrough:
		return "Write-through"
	default:
		return unknownEnumString(int64(d))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (d DiskIOWriteMode) Ptr() *DiskIOWriteMode {
	return &d
}

/*
	Default save path
*/

// GetDefaultSavePath retrieves the default save path.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-default-save-path
func (c *Client) GetDefaultSavePath(ctx context.Context) (path string, err error) {
	req, err := c.requestBuild(ctx, "GET", applicationAPIName, "defaultSavePath", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &path, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// Cookie represents a cookie that is sent by qBittorrent when downloading .torrent files. Printing it (String,
// GoString, any fmt verb but %p) prints its Value as "[redacted]", where fmt calls these methods: directly, in a
// slice, a map or an exported field. fmt does not call them for %p (and %#p), which it handles first: on a Cookie
// value (not a pointer) it reports a bad verb and prints the fields by reflection, the Value in clear. Nor for a
// value it reaches through an unexported struct field: it prints it by reflection there too (keep cookies out of
// the unexported fields of what you print). The JSON encoding is unchanged.
// See https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-cookies
// and https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-cookies
type Cookie struct {
	Name           string    `json:"name,omitempty"`   // Cookie name
	Domain         string    `json:"domain,omitempty"` // Domain the cookie is sent to
	Path           string    `json:"path,omitempty"`   // Path the cookie is sent to
	Value          string    `json:"value,omitempty"`  // Cookie value
	ExpirationDate time.Time `json:"-"`                // Expiration date, zero for a session cookie (the server sends -1)
}

// UnmarshalJSON implements json.Unmarshaler to convert the Unix timestamp into a time.Time
// (-1, sent for a session cookie, and 0 decode to the zero time.Time).
func (c *Cookie) UnmarshalJSON(data []byte) error {
	type mask Cookie
	tmp := struct {
		*mask
		ExpirationDate int64 `json:"expirationDate"`
	}{
		mask: (*mask)(c),
	}
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	c.ExpirationDate = timeFromUnix(tmp.ExpirationDate)
	return nil
}

// MarshalJSON implements json.Marshaler to convert the time.Time into a Unix timestamp. A zero ExpirationDate
// (session cookie) omits the key: the server would read -1 as a valid date in 1969 (an expired cookie).
func (c Cookie) MarshalJSON() ([]byte, error) {
	type mask Cookie
	tmp := struct {
		mask
		ExpirationDate int64 `json:"expirationDate,omitempty"`
	}{
		mask: mask(c),
	}
	if !c.ExpirationDate.IsZero() {
		tmp.ExpirationDate = c.ExpirationDate.Unix()
	}
	return json.Marshal(tmp)
}

// String prints the cookie with its Value printed as "[redacted]" when not empty (a cookie value is often a
// session token). The JSON encoding is unchanged.
func (c Cookie) String() string {
	return fmt.Sprintf("{Name:%s Domain:%s Path:%s Value:%s ExpirationDate:%v}", c.Name, c.Domain, c.Path, redactSecret(c.Value), c.ExpirationDate)
}

// GoString prints the cookie (%#v) with its Value redacted as by String.
func (c Cookie) GoString() string {
	return fmt.Sprintf("qbtapi.Cookie{Name:%q, Domain:%q, Path:%q, Value:%q, ExpirationDate:%#v}", c.Name, c.Domain, c.Path, redactSecret(c.Value), c.ExpirationDate)
}

// Format implements fmt.Formatter: every verb prints the redacted text of String (%#v the one of GoString),
// so that no verb prints the value by reflection (but %p, see Cookie).
func (c Cookie) Format(state fmt.State, verb rune) {
	formatRedacted(state, verb, c.String(), c.GoString())
}

// GetCookies returns the cookies that are sent by qBittorrent when downloading .torrent files.
// qBittorrent ≥ 5.1 (documented in the wiki of 5.0, but added by 5.1): older servers answer with a 404 HTTPError.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-cookies
func (c *Client) GetCookies(ctx context.Context) (cookies []Cookie, err error) {
	req, err := c.requestBuild(ctx, "GET", applicationAPIName, "cookies", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &cookies, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// SetCookies sets the cookies that are sent by qBittorrent when downloading .torrent files. It replaces the
// whole list of the server: the cookies not given are deleted (nil deletes every cookie; read them with
// GetCookies to add one). A name or a value with a non ASCII character is refused: the server stores the
// name in Latin-1 and the value in UTF-8 but sends both back in Latin-1, so they would come back mangled.
// qBittorrent ≥ 5.1 (documented in the wiki of 5.0, but added by 5.1): older servers answer with a 404 HTTPError.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-cookies
func (c *Client) SetCookies(ctx context.Context, cookies []Cookie) (err error) {
	for _, cookie := range cookies {
		for name, text := range map[string]string{"name": cookie.Name, "value": cookie.Value} {
			if strings.ContainsFunc(text, func(r rune) bool { return r > unicode.MaxASCII }) {
				err = fmt.Errorf("the %s of the cookie %q holds a non ASCII character (the server sends it back mangled)", name, cookie.Name)
				return
			}
		}
	}
	// First we need to marshal the cookies as json (the server rejects `null`: send an empty array instead)
	if cookies == nil {
		cookies = []Cookie{}
	}
	data, err := json.Marshal(cookies)
	if err != nil {
		err = fmt.Errorf("marshaling cookies failed: %w", err)
		return
	}
	// Continue normally
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "setCookies", map[string]string{
		"cookies": string(data),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Process info (not documented in the wiki)
*/

// ProcessInfo contains information about the running qBittorrent process (not documented in the wiki,
// qBittorrent ≥ 5.2).
type ProcessInfo struct {
	LaunchTime time.Time `json:"-"` // Time the process was launched
}

// UnmarshalJSON implements json.Unmarshaler (launch_time is a Unix timestamp in seconds).
func (pi *ProcessInfo) UnmarshalJSON(data []byte) (err error) {
	var tmp struct {
		LaunchTime int64 `json:"launch_time"`
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	pi.LaunchTime = timeFromUnix(tmp.LaunchTime)
	return
}

// MarshalJSON implements json.Marshaler (the reverse of UnmarshalJSON).
func (pi ProcessInfo) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		LaunchTime int64 `json:"launch_time"`
	}{
		LaunchTime: timeToUnix(pi.LaunchTime, timeNeverWireValue),
	})
}

// GetProcessInfo returns information about the running qBittorrent process (its launch time).
// Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/23357).
func (c *Client) GetProcessInfo(ctx context.Context) (info ProcessInfo, err error) {
	req, err := c.requestBuild(ctx, "GET", applicationAPIName, "processInfo", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &info, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Free space (not documented in the wiki)
*/

// GetFreeSpaceAtPath returns the free disk space of the file system holding path (as seen by the server).
// Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/23856).
func (c *Client) GetFreeSpaceAtPath(ctx context.Context, path string) (freeSpace cunits.Bits, err error) {
	if path == "" {
		err = errors.New("path can't be empty")
		return
	}
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "getFreeSpaceAtPath", map[string]string{
		"path": path,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var raw string
	if err = c.requestExecute(req, &raw, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	bytes, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		err = fmt.Errorf("parsing free space %q failed: %w", raw, err)
		return
	}
	if bytes < 0 {
		err = fmt.Errorf("the server could not compute the free space at %q", path)
		return
	}
	freeSpace = bitsFromBytes(bytes)
	return
}

/*
	Directory content (not documented in the wiki)
*/

// DirectoryContentMode selects the entries listed by GetDirectoryContent.
type DirectoryContentMode string

const (
	DirectoryContentAll   DirectoryContentMode = "all"   // Directories and files (the server default)
	DirectoryContentDirs  DirectoryContentMode = "dirs"  // Directories only
	DirectoryContentFiles DirectoryContentMode = "files" // Files only
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (dcm DirectoryContentMode) Ptr() *DirectoryContentMode {
	return &dcm
}

func directoryContentParameters(dirPath string, mode DirectoryContentMode) (parameters map[string]string, err error) {
	// absolute on the server: Unix ("/..."), Windows drive ("C:\...") or Windows UNC ("\\server\share") path
	if !strings.HasPrefix(dirPath, "/") && !strings.HasPrefix(dirPath, `\\`) && (len(dirPath) <= 2 || dirPath[1] != ':') {
		err = fmt.Errorf("dirPath must be an absolute path (got %q)", dirPath)
		return
	}
	parameters = map[string]string{"dirPath": dirPath}
	switch mode {
	case "":
	case DirectoryContentAll, DirectoryContentDirs, DirectoryContentFiles:
		parameters["mode"] = string(mode)
	default:
		err = fmt.Errorf("invalid directory content mode %q", mode)
	}
	return
}

// GetDirectoryContent lists the entries of a directory of the server (absolute paths of its direct children,
// in no particular order). dirPath must be absolute on the server: a Unix path, a Windows drive path or a
// Windows UNC path (\\server\share). mode can be empty (DirectoryContentAll). A directory that does not exist
// gives a 404 HTTPError. The server leaves out "." and "..", the hidden entries (dot files on Unix, the hidden
// attribute on Windows) and the system ones (sockets, FIFOs, devices, broken links), on every v5 version.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetDirectoryContent(ctx context.Context, dirPath string, mode DirectoryContentMode) (paths []string, err error) {
	parameters, err := directoryContentParameters(dirPath, mode)
	if err != nil {
		return
	}
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "getDirectoryContent", parameters, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &paths, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// DirectoryEntryType is the type of a DirectoryEntry.
type DirectoryEntryType string

const (
	DirectoryEntryDir   DirectoryEntryType = "dir"  // Directory
	DirectoryEntryFile  DirectoryEntryType = "file" // Regular file
	DirectoryEntryOther DirectoryEntryType = ""     // Anything else (no type sent by the server)
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (det DirectoryEntryType) Ptr() *DirectoryEntryType {
	return &det
}

// DirectoryEntry is an entry of GetDirectoryContentWithMetadata (not documented in the wiki, qBittorrent ≥ 5.2).
type DirectoryEntry struct {
	Name                 string             `json:"name"`           // Entry name (not a full path)
	Type                 DirectoryEntryType `json:"type,omitempty"` // Entry type
	Size                 cunits.Bits        `json:"-"`              // Size of a file (0 for the other types)
	CreationDate         time.Time          `json:"-"`              // Creation date, zero if unknown (not supported by every file system)
	LastAccessDate       time.Time          `json:"-"`              // Last access date, zero if unknown
	LastModificationDate time.Time          `json:"-"`              // Last modification date, zero if unknown
}

// UnmarshalJSON implements json.Unmarshaler (sizes in bytes, dates as Unix timestamps, -1 if unknown).
func (de *DirectoryEntry) UnmarshalJSON(data []byte) (err error) {
	type mask DirectoryEntry
	tmp := struct {
		*mask
		Size                 int64 `json:"size"`
		CreationDate         int64 `json:"creation_date"`
		LastAccessDate       int64 `json:"last_access_date"`
		LastModificationDate int64 `json:"last_modification_date"`
	}{
		mask: (*mask)(de),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	de.Size = bitsFromBytes(tmp.Size)
	de.CreationDate = timeFromUnix(tmp.CreationDate)
	de.LastAccessDate = timeFromUnix(tmp.LastAccessDate)
	de.LastModificationDate = timeFromUnix(tmp.LastModificationDate)
	return
}

// MarshalJSON implements json.Marshaler (the reverse of UnmarshalJSON: size is only sent for files).
func (de DirectoryEntry) MarshalJSON() ([]byte, error) {
	type mask DirectoryEntry
	tmp := struct {
		mask
		Size                 *int64 `json:"size,omitempty"`
		CreationDate         int64  `json:"creation_date"`
		LastAccessDate       int64  `json:"last_access_date"`
		LastModificationDate int64  `json:"last_modification_date"`
	}{
		mask:                 mask(de),
		CreationDate:         timeToUnix(de.CreationDate, timeNeverWireValue),
		LastAccessDate:       timeToUnix(de.LastAccessDate, timeNeverWireValue),
		LastModificationDate: timeToUnix(de.LastModificationDate, timeNeverWireValue),
	}
	if de.Type == DirectoryEntryFile {
		tmp.Size = Int64(bitsToBytes(de.Size))
	}
	return json.Marshal(tmp)
}

// GetDirectoryContentWithMetadata lists the entries of a directory of the server with their metadata (the
// entries GetDirectoryContent lists). mode can be empty (DirectoryContentAll). A directory that does not exist
// gives a 404 HTTPError. Older servers ignore the metadata request and send plain paths: this is reported as
// an error.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/22813).
func (c *Client) GetDirectoryContentWithMetadata(ctx context.Context, dirPath string, mode DirectoryContentMode) (entries []DirectoryEntry, err error) {
	parameters, err := directoryContentParameters(dirPath, mode)
	if err != nil {
		return
	}
	parameters["withMetadata"] = "true"
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "getDirectoryContent", parameters, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var raw []byte
	if err = c.requestExecute(req, &raw, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	var plain []string
	if json.Unmarshal(raw, &plain) == nil && len(plain) > 0 {
		err = errors.New("the server ignored withMetadata (qBittorrent < 5.2)")
		return
	}
	if err = json.Unmarshal(raw, &entries); err != nil {
		err = fmt.Errorf("decoding directory entries failed: %w", err)
	}
	return
}

/*
	Network interfaces (not documented in the wiki)
*/

// NetworkInterface is a network interface of the server that has at least one address.
type NetworkInterface struct {
	Name string `json:"name"`  // Human readable name
	ID   string `json:"value"` // Interface identifier, as used by ApplicationPreferences.CurrentNetworkInterface and GetNetworkInterfaceAddresses
}

// GetNetworkInterfaces lists the network interfaces of the server that have at least one address.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetNetworkInterfaces(ctx context.Context) (interfaces []NetworkInterface, err error) {
	req, err := c.requestBuild(ctx, "GET", applicationAPIName, "networkInterfaceList", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &interfaces, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// GetNetworkInterfaceAddresses lists the IP addresses of a network interface of the server (its
// NetworkInterface.ID), or of every interface when interfaceID is empty. An unknown interface gives an
// empty list.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetNetworkInterfaceAddresses(ctx context.Context, interfaceID string) (addresses []netip.Addr, err error) {
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "networkInterfaceAddressList", map[string]string{
		"iface": interfaceID,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &addresses, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	API key (not documented in the wiki)
*/

// RotateAPIKey generates a new WebUI API key and returns it: it replaces the previous key, which stops working
// at once. Any authentication mode may call it. When the client itself uses APIKeyAuth, it switches to the
// new key after the call succeeds (requests already in flight with the old key may fail with a 403 HTTPError).
// A failed call may still have rotated the key (the server applies it before answering: an answer lost to a
// timeout, the end of ctx or a dropped connection): an APIKeyAuth client then keeps the old key and gets 403
// HTTPErrors, read the new key through another authentication mode (ApplicationPreferences.WebUIAPIKey) or the
// WebUI.
// Concurrent calls on the same client are serialized, so that it always ends up with the last key the server
// generated (the wait for the call of another goroutine ends with ctx). Older servers answer with a 404
// HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/23212).
func (c *Client) RotateAPIKey(ctx context.Context) (key string, err error) {
	if err = c.rotationLock.acquire(ctx); err != nil {
		err = fmt.Errorf("waiting for the key rotation in progress failed: %w", err)
		return
	}
	defer c.rotationLock.release()
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "rotateAPIKey", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var result struct {
		APIKey string `json:"apiKey"` // The new API key
	}
	if err = c.requestExecute(req, &result, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	if result.APIKey == "" {
		err = errors.New("the server returned an empty API key")
		return
	}
	key = result.APIKey
	if c.auth.mode == authModeAPIKey {
		c.setAPIKey(key)
	}
	return
}

// DeleteAPIKey deletes the WebUI API key: requests authenticated with it fail with a 403 HTTPError from then on.
// Any authentication mode may call it. When the client itself uses APIKeyAuth it keeps its (now invalid) key,
// so its next requests fail with a 403 HTTPError. Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/23388).
func (c *Client) DeleteAPIKey(ctx context.Context) (err error) {
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "deleteAPIKey", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Test e-mail (not documented in the wiki)
*/

// SendTestEmail makes the server send a test e-mail with its e-mail notification preferences
// (ApplicationPreferences.MailNotification*). The server sends nothing, and still succeeds, when e-mail
// notifications are disabled; it sends the e-mail in the background, so a delivery failure is not reported
// here (only in the server log).
// Not documented in the wiki (qBittorrent ≥ 5.0, https://github.com/qbittorrent/qBittorrent/pull/20488).
func (c *Client) SendTestEmail(ctx context.Context) (err error) {
	req, err := c.requestBuild(ctx, "POST", applicationAPIName, "sendTestEmail", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}
