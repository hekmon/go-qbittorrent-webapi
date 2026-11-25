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
// a single SearchPluginsAll or SearchPluginsEnabled selector. category is a category ID supported by the
// plugins (see SearchPlugin.SupportedCategories), or SearchCategoryAll.
// The server returns a 409 Conflict HTTPError when Python is not available or when too many searches are
// running.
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
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "start", map[string]string{
		"pattern":  pattern,
		"plugins":  strings.Join(plugins, searchListSeparator),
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

// StopSearch stops a running search job.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#stop-search
func (c *Client) StopSearch(ctx context.Context, id int) (err error) {
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "stop", map[string]string{
		"id": strconv.Itoa(id),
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

// GetSearchStatus returns the status of search jobs.
// If id is nil, all jobs are returned.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-status
func (c *Client) GetSearchStatus(ctx context.Context, id *int) (jobs []SearchJob, err error) {
	var params map[string]string
	if id != nil {
		params = map[string]string{
			"id": strconv.Itoa(*id),
		}
	}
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
	DescrLink  string      `json:"descrLink"`  // URL of the torrent's description page (empty if the plugin does not provide it)
	FileName   string      `json:"fileName"`   // Name of the file
	FileSize   cunits.Bits `json:"-"`          // Size of the file (0 if unknown: the server sends -1 or 0)
	FileURL    string      `json:"fileUrl"`    // Torrent download link (usually either .torrent file or magnet link)
	NbLeechers int         `json:"nbLeechers"` // Number of leechers, -1 if unknown
	NbSeeders  int         `json:"nbSeeders"`  // Number of seeders, -1 if unknown
	SiteURL    string      `json:"siteUrl"`    // URL of the torrent site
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

// GetSearchResults returns the results of a search job. limit (0 or negative for no limit) and offset
// (negative to count backwards from the end) are optional and can be nil.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-search-results
func (c *Client) GetSearchResults(ctx context.Context, id int, limit, offset *int) (results SearchResults, err error) {
	params := map[string]string{
		"id": strconv.Itoa(id),
	}
	if limit != nil {
		params["limit"] = strconv.Itoa(*limit)
	}
	if offset != nil {
		params["offset"] = strconv.Itoa(*offset)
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

// DeleteSearch deletes a search job.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#delete-search
func (c *Client) DeleteSearch(ctx context.Context, id int) (err error) {
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "delete", map[string]string{
		"id": strconv.Itoa(id),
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

// InstallSearchPlugin installs one or more search plugins from the given sources.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#install-search-plugin
func (c *Client) InstallSearchPlugin(ctx context.Context, sources []string) (err error) {
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "installPlugin", map[string]string{
		"sources": strings.Join(sources, searchListSeparator),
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

// UninstallSearchPlugin uninstalls one or more search plugins by name.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#uninstall-search-plugin
func (c *Client) UninstallSearchPlugin(ctx context.Context, names []string) (err error) {
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "uninstallPlugin", map[string]string{
		"names": strings.Join(names, searchListSeparator),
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

// EnableSearchPlugin enables or disables one or more search plugins by name.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#enable-search-plugin
func (c *Client) EnableSearchPlugin(ctx context.Context, names []string, enable bool) (err error) {
	req, err := c.requestBuild(ctx, "POST", searchAPIName, "enablePlugin", map[string]string{
		"names":  strings.Join(names, searchListSeparator),
		"enable": strconv.FormatBool(enable),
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
// magnet link (added directly). The torrent is added asynchronously with the default options: the server
// reports no download or add error, list the torrents to check the result.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) DownloadSearchResult(ctx context.Context, torrentURL, pluginName string) (err error) {
	if torrentURL == "" || pluginName == "" {
		err = errors.New("torrentURL and pluginName can't be empty")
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
