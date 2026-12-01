package qbtapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/cunits/v3"
)

/*
	Search
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#search
*/

const (
	searchAPIName = "search"
	// separator of the plugins, sources and names lists of the search endpoints
	searchListSeparator = "|"
)

// searchPluginNamesParameter joins plugin names for the `plugins` / `names` lists, refusing a name containing
// the separator (the server would split it: plugin names never contain it).
func searchPluginNamesParameter(names []string) (joined string, err error) {
	for _, name := range names {
		if strings.Contains(name, searchListSeparator) {
			err = fmt.Errorf("plugin name %q contains %q, the separator of the list", name, searchListSeparator)
			return
		}
	}
	joined = strings.Join(names, searchListSeparator)
	return
}

// searchPluginURLSchemes are the schemes of the plugin sources the server downloads (or reads) as URLs
// (Net::DownloadManager::hasSupportedScheme): QUrl reads their percent-escapes, so "%7C" is the same URL as "|".
var searchPluginURLSchemes = []string{"http:", "https:", "ftp:", "file:"}

// searchPluginSourceParameter encodes a plugin source for the `sources` list: the separator percent-encoded
// in a URL, refused in a path (the server reads a path as is).
func searchPluginSourceParameter(source string) (encoded string, err error) {
	if !strings.Contains(source, searchListSeparator) {
		encoded = source
		return
	}
	lowerSource := strings.ToLower(source)
	for _, scheme := range searchPluginURLSchemes {
		if strings.HasPrefix(lowerSource, scheme) {
			encoded = strings.ReplaceAll(source, searchListSeparator, "%7C")
			return
		}
	}
	err = fmt.Errorf("plugin path %q contains %q, the separator of the list", source, searchListSeparator)
	return
}

// Special plugins and category selectors understood by StartSearch.
const (
	SearchPluginsAll     = "all"     // Use every installed plugin (as the only element of the plugins list)
	SearchPluginsEnabled = "enabled" // Use every enabled plugin (as the only element of the plugins list)
	SearchCategoryAll    = "all"     // Search in every category
)

/*
	Start search
*/

// StartSearch starts a new search and returns the job ID. plugins is the list of the plugin names to use, or
// a single SearchPluginsAll or SearchPluginsEnabled selector; a name containing "|" (the separator of the list)
// is refused. category is a category ID supported by the plugins (see SearchPlugin.SupportedCategories), or
// SearchCategoryAll.
// The server returns a 409 Conflict HTTPError when Python is not available or when too many searches are
// running.
//
// On qBittorrent ≤ 5.2 the search jobs belong to the WebUI session that started them: a new session (Login, the
// automatic login of PasswordAuth after the session expired, another Client, a server restart) does not see
// them (a 404 HTTPError for their IDs, no job in GetSearchStatuses), and they are stopped and deleted when the
// session ends (Logout, expiry). qBittorrent ≥ 5.3 keeps them for every session.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#start-search
func (c *Client) StartSearch(ctx context.Context, pattern string, plugins []string, category string) (jobID int, err error) {
	if strings.TrimSpace(pattern) == "" {
		err = errors.New("pattern can not be empty")
		return
	}
	if len(plugins) == 0 {
		err = errors.New("at least one plugin (or SearchPluginsAll / SearchPluginsEnabled) is required")
		return
	}
	if category == "" {
		err = errors.New("category can not be empty (use SearchCategoryAll for every category)")
		return
	}
	pluginNames, err := searchPluginNamesParameter(plugins)
	if err != nil {
		err = fmt.Errorf("invalid plugins: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "start", map[string]string{
		"pattern":  pattern,
		"plugins":  pluginNames,
		"category": category,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var resp struct {
		ID int `json:"id"` // ID of the search job
	}
	if err = c.requestExecute(req, &resp, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	jobID = resp.ID
	return
}

/*
	Stop search
*/

// searchJobIDParameter encodes a search job ID: the server reads it as a 32 bits int, and reads a bigger one
// as 0 (every job for search/status, no job for the others).
func searchJobIDParameter(id int) (encoded string, err error) {
	if err = checkInt32Parameter("search job ID", int64(id)); err != nil {
		return
	}
	encoded = strconv.Itoa(id)
	return
}

// StopSearch stops a running search job (its results stay available until DeleteSearch). An unknown job gives
// a 404 HTTPError; stopping a job already stopped succeeds.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#stop-search
func (c *Client) StopSearch(ctx context.Context, id int) (err error) {
	encodedID, err := searchJobIDParameter(id)
	if err != nil {
		return
	}
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "stop", map[string]string{
		"id": encodedID,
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
	Get search status
*/

// SearchJobStatus is the status of a search job.
type SearchJobStatus string

const (
	SearchJobStatusRunning SearchJobStatus = "Running" // The search is running
	SearchJobStatusStopped SearchJobStatus = "Stopped" // The search is finished or was stopped
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (sjs SearchJobStatus) Ptr() *SearchJobStatus {
	return &sjs
}

// SearchJob represents the status of a search job.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-status
type SearchJob struct {
	ID     int             `json:"id"`     // ID of the search job
	Status SearchJobStatus `json:"status"` // Current status of the search job
	Total  int             `json:"total"`  // Total number of results. If the status is Running this number may continue to increase
	// undocumented
	Pattern string `json:"pattern"` // Searched pattern (qBittorrent ≥ 5.3)
	// undocumented
	Category string `json:"category"` // Searched category (qBittorrent ≥ 5.3)
	// undocumented
	Plugins []string `json:"plugins"` // Plugins used by the search (the special selectors are resolved, qBittorrent ≥ 5.3)
}

// GetSearchStatus returns the status of the search job id. An unknown job gives a 404 HTTPError. The server
// gives every job a positive ID of 32 bits: id must be positive (the server reads 0 as "every job", see
// GetSearchStatuses) and at most 2147483647 (the server reads a bigger one as 0).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-status
func (c *Client) GetSearchStatus(ctx context.Context, id int) (job SearchJob, err error) {
	if id <= 0 {
		err = fmt.Errorf("search job ID must be positive (got %d)", id)
		return
	}
	encodedID, err := searchJobIDParameter(id)
	if err != nil {
		return
	}
	jobs, err := c.getSearchStatuses(ctx, map[string]string{
		"id": encodedID,
	})
	if err != nil {
		return
	}
	if len(jobs) != 1 || jobs[0].ID != id {
		err = fmt.Errorf("expected the status of the search job %d, the server returned %d jobs", id, len(jobs))
		if len(jobs) == 1 {
			err = fmt.Errorf("expected the status of the search job %d, the server returned the job %d", id, jobs[0].ID)
		}
		return
	}
	job = jobs[0]
	return
}

// GetSearchStatuses returns the status of every search job.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-status
func (c *Client) GetSearchStatuses(ctx context.Context) (jobs []SearchJob, err error) {
	jobs, err = c.getSearchStatuses(ctx, nil)
	return
}

// getSearchStatuses is the shared implementation of GetSearchStatus and GetSearchStatuses.
func (c *Client) getSearchStatuses(ctx context.Context, params map[string]string) (jobs []SearchJob, err error) {
	req, err := c.requestBuild(ctx, "GET", searchAPIName, "status", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &jobs, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Get search results
*/

// SearchResults contains the results of a search query.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-results
type SearchResults struct {
	Results []SearchResult  `json:"results"` // Results
	Status  SearchJobStatus `json:"status"`  // Current status of the search job
	Total   int             `json:"total"`   // Total number of results. If the status is Running this number may continue to increase
}

// SearchResult represents a single search result.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-results
type SearchResult struct {
	DescriptionURL string      `json:"descrLink"`  // URL of the torrent's description page (empty if the plugin does not provide it)
	FileName       string      `json:"fileName"`   // Name of the file
	FileSize       cunits.Bits `json:"-"`          // Size of the file (0 if unknown: the server sends -1 or 0)
	FileURL        string      `json:"fileUrl"`    // Torrent download link (usually either .torrent file or magnet link)
	NumLeeches     int64       `json:"nbLeechers"` // Number of leechers, -1 if unknown (64 bits: the server keeps any integer the plugin prints)
	NumSeeds       int64       `json:"nbSeeders"`  // Number of seeders, -1 if unknown (64 bits, as NumLeeches)
	SiteURL        string      `json:"siteUrl"`    // URL of the torrent site
	// undocumented
	EngineName string `json:"engineName"` // Name of the plugin that found the result
	// undocumented
	PubDate time.Time `json:"-"` // Publication date (zero if unknown: -1 on the wire)
}

// UnmarshalJSON decodes the server wire format into the Go types of SearchResult (units, timestamps, sentinel values).
func (sr *SearchResult) UnmarshalJSON(data []byte) (err error) {
	type mask SearchResult
	tmp := struct {
		*mask
		// Custom unmarshaling
		FileSize int64 `json:"fileSize"` // Size of the file in bytes, -1 if unknown
		PubDate  int64 `json:"pubDate"`  // Publication date (Unix Epoch), -1 if unknown
	}{
		mask: (*mask)(sr),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	sr.FileSize = bitsFromBytes(tmp.FileSize)
	sr.PubDate = timeFromUnix(tmp.PubDate)
	return
}

// MarshalJSON encodes SearchResult back into the server wire format (the reverse of UnmarshalJSON).
func (sr SearchResult) MarshalJSON() ([]byte, error) {
	type mask SearchResult
	tmp := struct {
		mask
		// Custom marshaling
		FileSize int64 `json:"fileSize"` // Size of the file in bytes
		PubDate  int64 `json:"pubDate"`  // Publication date (Unix Epoch), -1 if unknown
	}{
		mask:     mask(sr),
		FileSize: bitsToBytes(sr.FileSize),
		PubDate:  timeToUnix(sr.PubDate, timeNeverWireValue),
	}
	return json.Marshal(tmp)
}

// GetSearchResults returns the results of the search job id, from offset (0 for the first result; a negative
// offset counts from the end, e.g. -10 for the 10 last results) and at most limit of them (0, or a negative
// limit, for every result). An offset beyond the number of results (or before the first one) gives a 409
// HTTPError, an unknown job a 404 HTTPError. SearchResults.Total is always the total number of results. The
// server reads the three values as 32 bits ints (a bigger one as 0): a value out of that range is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-results
func (c *Client) GetSearchResults(ctx context.Context, id, limit, offset int) (results SearchResults, err error) {
	encodedID, err := searchJobIDParameter(id)
	if err != nil {
		return
	}
	for name, value := range map[string]int{"limit": limit, "offset": offset} {
		if err = checkInt32Parameter(name, int64(value)); err != nil {
			return
		}
	}
	params := map[string]string{
		"id": encodedID,
	}
	// 0 is the server default of both (absent parameters read as 0)
	if limit != 0 {
		params["limit"] = strconv.Itoa(limit)
	}
	if offset != 0 {
		params["offset"] = strconv.Itoa(offset)
	}
	req, err := c.requestBuild(ctx, "GET", searchAPIName, "results", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &results, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Delete search
*/

// DeleteSearch deletes a search job. An unknown job gives a 404 HTTPError.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#delete-search
func (c *Client) DeleteSearch(ctx context.Context, id int) (err error) {
	encodedID, err := searchJobIDParameter(id)
	if err != nil {
		return
	}
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "delete", map[string]string{
		"id": encodedID,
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
	Get search plugins
*/

// SearchPluginCategory represents a category supported by a search plugin.
type SearchPluginCategory struct {
	ID   string `json:"id"`   // Category ID, to use with StartSearch
	Name string `json:"name"` // Category display name
}

// SearchPlugin represents an installed search plugin.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-plugins
type SearchPlugin struct {
	Enabled             bool                   `json:"enabled"`             // Whether the plugin is enabled
	FullName            string                 `json:"fullName"`            // Full name of the plugin
	Name                string                 `json:"name"`                // Short name of the plugin
	SupportedCategories []SearchPluginCategory `json:"supportedCategories"` // List of category objects (the first one is always SearchCategoryAll)
	URL                 string                 `json:"url"`                 // URL of the torrent site
	Version             string                 `json:"version"`             // Installed version of the plugin
}

// GetSearchPlugins returns all installed search plugins.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-plugins
func (c *Client) GetSearchPlugins(ctx context.Context) (plugins []SearchPlugin, err error) {
	req, err := c.requestBuild(ctx, "GET", searchAPIName, "plugins", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &plugins, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Install search plugin
*/

// InstallSearchPlugins installs one or more search plugins from the given sources (URLs or paths of the plugin
// files as seen by the server) (search/installPlugin). The server reports no failure: it downloads the URLs in
// the background, and a bad source or plugin only shows in the server log; list the plugins to check
// (GetSearchPlugins). A "|" (the separator of the list) is percent-encoded in a URL (the same URL for the
// server) and refused in a path.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#install-search-plugin
func (c *Client) InstallSearchPlugins(ctx context.Context, sources []string) (err error) {
	encoded := make([]string, len(sources))
	for index, source := range sources {
		if encoded[index], err = searchPluginSourceParameter(source); err != nil {
			err = fmt.Errorf("invalid sources: %w", err)
			return
		}
	}
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "installPlugin", map[string]string{
		"sources": strings.Join(encoded, searchListSeparator),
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
	Uninstall search plugin
*/

// searchPluginNameWildcards are the characters the server reads as wildcards in the name of a plugin to
// uninstall: it deletes the files of the plugins folder matching "<name>.*" (QDirIterator name filter).
const searchPluginNameWildcards = "*?[]"

// UninstallSearchPlugins uninstalls one or more search plugins by name (search/uninstallPlugin). The server
// reports no failure (an unknown plugin is ignored, the others only show in the server log): list the plugins
// to check (GetSearchPlugins). A name containing "|" (the separator of the list) is refused, and so is a name
// containing a wildcard ("*", "?", "[" or "]"): the server deletes the files matching "<name>.*" in its
// plugins folder, which would remove other plugins (every v5 version).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#uninstall-search-plugin
func (c *Client) UninstallSearchPlugins(ctx context.Context, names []string) (err error) {
	for _, name := range names {
		if strings.ContainsAny(name, searchPluginNameWildcards) {
			err = fmt.Errorf("invalid names: plugin name %q contains a wildcard (%q): the server would delete the other plugins it matches", name, searchPluginNameWildcards)
			return
		}
	}
	pluginNames, err := searchPluginNamesParameter(names)
	if err != nil {
		err = fmt.Errorf("invalid names: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "uninstallPlugin", map[string]string{
		"names": pluginNames,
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
	Enable search plugin
*/

// SetSearchPluginsEnabled enables (true) or disables (false) one or more search plugins by name
// (search/enablePlugin). The server reports no failure (an unknown plugin is ignored): list the plugins to
// check (GetSearchPlugins). A name containing "|" (the separator of the list) is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#enable-search-plugin
func (c *Client) SetSearchPluginsEnabled(ctx context.Context, names []string, enabled bool) (err error) {
	pluginNames, err := searchPluginNamesParameter(names)
	if err != nil {
		err = fmt.Errorf("invalid names: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "enablePlugin", map[string]string{
		"names":  pluginNames,
		"enable": strconv.FormatBool(enabled),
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
	Update search plugins
*/

// UpdateSearchPlugins checks the official plugins index and installs the newer versions. Beware: the server
// also installs every official plugin that is not installed yet (observed on qBittorrent 5.2.4, the same
// logic exists in every v5 release). The update runs asynchronously: the result is only logged by the server.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#update-search-plugins
func (c *Client) UpdateSearchPlugins(ctx context.Context) (err error) {
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "updatePlugins", nil, nil)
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
	Download torrent (not documented in the wiki)
*/

// DownloadSearchResult adds the torrent of a search result (SearchResult.FileURL) to the server, downloaded
// through the search plugin that found it (pluginName, the result's engine plugin) unless torrentURL is a
// magnet link (added directly, pluginName unused: it may be empty). The torrent is added asynchronously with the
// default options: the server reports no download or add error, list the torrents to check the result.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) DownloadSearchResult(ctx context.Context, torrentURL, pluginName string) (err error) {
	isMagnet := len(torrentURL) >= len(magnetURIScheme+":") && strings.EqualFold(torrentURL[:len(magnetURIScheme+":")], magnetURIScheme+":")
	if torrentURL == "" || (pluginName == "" && !isMagnet) { // the server reads "magnet:" in any case here
		err = errors.New("torrentURL can't be empty, nor pluginName unless torrentURL is a magnet link")
		return
	}
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "downloadTorrent", map[string]string{
		"torrentUrl": torrentURL,
		"pluginName": pluginName,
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
