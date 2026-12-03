package qbtapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime/multipart"
	"strconv"
	"strings"
	"time"
)

/*
	RSS (experimental)
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#rss-experimental
*/

const (
	rssAPIName = "rss"
)

/*
	Add folder
*/

// AddRSSFolder adds a new RSS folder at the given path (`folder\sub-folder`). An existing path or a missing
// parent folder gives a 409 HTTPError. qBittorrent 5.0.0 to 5.0.3 trim the path.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#add-folder
func (c *Client) AddRSSFolder(ctx context.Context, path string) (err error) {
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "addFolder", map[string]string{
		"path": path,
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
	Add feed
*/

// AddRSSFeedOptions are the optional parameters of AddRSSFeed.
type AddRSSFeedOptions struct {
	Path *string // Path of the new feed in the RSS tree (e.g. `folder\name`, the folder must exist); nil or empty: the feed URL, at the root
	// undocumented
	RefreshInterval *time.Duration // Refresh interval of the feed (whole seconds, truncated: 1 second at least, at most math.MaxInt32 seconds, about 68 years), nil or 0: the global interval (ApplicationPreferences.RSSRefreshInterval). qBittorrent ≥ 5.2, ignored before
}

// rssRefreshIntervalMax is the longest refresh interval of a feed: the server adds it to the current time in
// nanoseconds (std::chrono::system_clock, 64 bits: about 292 years from 1970), which a much longer interval overflows
// (the feed would then be refreshed at every refresh of the session).
const rssRefreshIntervalMax = math.MaxInt32 * time.Second

// validateRefreshInterval checks the refresh interval of a feed: 0 (the global interval), or 1 second (whole
// seconds on the wire: a shorter one would be read as 0, the global interval) up to rssRefreshIntervalMax.
func validateRefreshInterval(interval time.Duration) (err error) {
	switch {
	case interval < 0:
		err = fmt.Errorf("refresh interval can't be negative (got %v)", interval)
	case interval > 0 && interval < time.Second:
		err = fmt.Errorf("refresh interval %v is below a second (whole seconds on the wire: 0, the global interval)", interval)
	case interval > rssRefreshIntervalMax:
		err = fmt.Errorf("refresh interval %v is above %v (the server would overflow the next refresh time)", interval, rssRefreshIntervalMax)
	}
	return
}

// AddRSSFeed adds a new RSS feed. options can be nil (the feed is added at the root, named by its URL).
// An existing path or URL gives a 409 HTTPError. qBittorrent 5.0.0 to 5.0.3 trim the URL and the path.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#add-feed
func (c *Client) AddRSSFeed(ctx context.Context, url string, options *AddRSSFeedOptions) (err error) {
	if url == "" {
		err = errors.New("url can't be empty")
		return
	}
	// the server requires the path parameter (empty: the URL)
	params := map[string]string{
		"url":  url,
		"path": "",
	}
	if options != nil {
		if options.Path != nil {
			params["path"] = *options.Path
		}
		if options.RefreshInterval != nil {
			if err = validateRefreshInterval(*options.RefreshInterval); err != nil {
				return
			}
			params["refreshInterval"] = strconv.FormatInt(int64(*options.RefreshInterval/time.Second), 10)
		}
	}
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "addFeed", params, nil)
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
	Remove item
*/

// DeleteRSSItem deletes the folder or feed at the given path (rss/removeItem). An unknown path, or the root
// folder (an empty path), gives a 409 HTTPError. qBittorrent 5.0.0 to 5.0.3 trim the path.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#remove-item
func (c *Client) DeleteRSSItem(ctx context.Context, itemPath string) (err error) {
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "removeItem", map[string]string{
		"path": itemPath,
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
	Move item
*/

// MoveRSSItem moves or renames a folder or feed. An unknown item, the root folder (an empty itemPath), an
// existing or empty destination or a missing destination folder gives a 409 HTTPError. qBittorrent 5.0.0 to
// 5.0.3 trim both paths.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#move-item
func (c *Client) MoveRSSItem(ctx context.Context, itemPath, destPath string) (err error) {
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "moveItem", map[string]string{
		"itemPath": itemPath,
		"destPath": destPath,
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
	Get all items
*/

// GetRSSItems returns the RSS tree: the root folder, containing feeds and sub-folders (rss/items).
// If withData is true, the feeds also carry their current data (title, last build date, loading and error
// flags, articles).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-all-items
func (c *Client) GetRSSItems(ctx context.Context, withData bool) (root RSSFolder, err error) {
	params := map[string]string{
		"withData": strconv.FormatBool(withData),
	}
	req, err := c.requestBuild(ctx, "GET", rssAPIName, "items", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &root, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// RSSFolder is a folder of the RSS tree: its items (feeds and sub-folders) by name.
type RSSFolder map[string]RSSItem

// RSSItem is an item of the RSS tree: either a feed (Feed is non nil) or a folder (Folder is non nil,
// possibly empty). On the wire a feed is an object with a string `uid`, a folder is an object of items.
type RSSItem struct {
	Feed   *RSSFeed  `json:"-"` // The feed, nil if the item is a folder
	Folder RSSFolder `json:"-"` // The folder content, nil if the item is a feed
}

// IsFeed returns true if the item is a feed (false for a folder).
func (ri RSSItem) IsFeed() bool {
	return ri.Feed != nil
}

// UnmarshalJSON decodes the server wire format into the Go types of RSSItem (units, timestamps, sentinel values).
func (ri *RSSItem) UnmarshalJSON(data []byte) (err error) {
	// a feed always has a string uid (a folder may contain an item named "uid", but it is an object)
	var probe struct {
		UID optionalJSONValue `json:"uid"`
	}
	if err = json.Unmarshal(data, &probe); err != nil {
		return
	}
	*ri = RSSItem{}
	if _, isString := probe.UID.value.(string); probe.UID.present && isString {
		ri.Feed = new(RSSFeed)
		if err = json.Unmarshal(data, ri.Feed); err != nil {
			err = fmt.Errorf("decoding feed failed: %w", err)
		}
		return
	}
	ri.Folder = RSSFolder{}
	if err = json.Unmarshal(data, &ri.Folder); err != nil {
		err = fmt.Errorf("decoding folder failed: %w", err)
	}
	return
}

// MarshalJSON encodes RSSItem back into the server wire format (the reverse of UnmarshalJSON).
func (ri RSSItem) MarshalJSON() ([]byte, error) {
	if ri.Feed != nil {
		return json.Marshal(ri.Feed)
	}
	if ri.Folder == nil {
		return json.Marshal(RSSFolder{})
	}
	return json.Marshal(ri.Folder)
}

// RSSFeed is a feed of the RSS tree. The data fields (Title to Articles) are only sent when the items are
// requested with data: HasData tells whether they were.
type RSSFeed struct {
	UID string `json:"uid"` // Unique ID of the feed (UUID between braces)
	URL string `json:"url"` // URL of the feed
	// undocumented
	RefreshInterval time.Duration `json:"-"` // Refresh interval of this feed, 0 when the global interval is used (qBittorrent ≥ 5.2, seconds on the wire)
	HasData         bool          `json:"-"` // True if the data fields below were sent (items requested with data)
	// undocumented
	Title string `json:"-"` // Title of the feed (data)
	// undocumented
	LastBuildDate string `json:"-"` // Last build date, as written in the feed (data)
	// undocumented
	IsLoading bool `json:"-"` // True while the feed is being downloaded (data)
	// undocumented
	HasError bool `json:"-"` // True if the last download or parsing of the feed failed (data)
	// undocumented
	Articles []RSSArticle `json:"-"` // Articles of the feed (data)
}

// UnmarshalJSON decodes the server wire format into the Go types of RSSFeed (units, timestamps, sentinel values).
func (rf *RSSFeed) UnmarshalJSON(data []byte) (err error) {
	type mask RSSFeed
	tmp := struct {
		*mask
		// Custom unmarshaling
		RefreshInterval int64        `json:"refreshInterval"` // Refresh interval (seconds), absent when the global interval is used
		Title           *string      `json:"title"`           // Title of the feed (data)
		LastBuildDate   *string      `json:"lastBuildDate"`   // Last build date (data)
		IsLoading       *bool        `json:"isLoading"`       // Loading flag (data)
		HasError        *bool        `json:"hasError"`        // Error flag (data)
		Articles        []RSSArticle `json:"articles"`        // Articles (data)
	}{
		mask: (*mask)(rf),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	rf.RefreshInterval = time.Duration(tmp.RefreshInterval) * time.Second
	rf.HasData = tmp.IsLoading != nil
	rf.Title, rf.LastBuildDate, rf.IsLoading, rf.HasError, rf.Articles = "", "", false, false, nil
	if rf.HasData {
		if tmp.Title != nil {
			rf.Title = *tmp.Title
		}
		if tmp.LastBuildDate != nil {
			rf.LastBuildDate = *tmp.LastBuildDate
		}
		rf.IsLoading = *tmp.IsLoading
		if tmp.HasError != nil {
			rf.HasError = *tmp.HasError
		}
		rf.Articles = tmp.Articles
		if rf.Articles == nil {
			rf.Articles = []RSSArticle{}
		}
	}
	return
}

// MarshalJSON encodes RSSFeed back into the server wire format (the reverse of UnmarshalJSON).
func (rf RSSFeed) MarshalJSON() ([]byte, error) {
	type mask RSSFeed
	refreshInterval := int64(rf.RefreshInterval / time.Second)
	if !rf.HasData {
		return json.Marshal(struct {
			mask
			// Custom marshaling
			RefreshInterval int64 `json:"refreshInterval,omitempty"` // Refresh interval (seconds), absent when the global interval is used
		}{
			mask:            mask(rf),
			RefreshInterval: refreshInterval,
		})
	}
	articles := rf.Articles
	if articles == nil {
		articles = []RSSArticle{}
	}
	return json.Marshal(struct {
		mask
		// Custom marshaling
		RefreshInterval int64        `json:"refreshInterval,omitempty"` // Refresh interval (seconds), absent when the global interval is used
		Title           string       `json:"title"`                     // Title of the feed (data)
		LastBuildDate   string       `json:"lastBuildDate"`             // Last build date (data)
		IsLoading       bool         `json:"isLoading"`                 // Loading flag (data)
		HasError        bool         `json:"hasError"`                  // Error flag (data)
		Articles        []RSSArticle `json:"articles"`                  // Articles (data)
	}{
		mask:            mask(rf),
		RefreshInterval: refreshInterval,
		Title:           rf.Title,
		LastBuildDate:   rf.LastBuildDate,
		IsLoading:       rf.IsLoading,
		HasError:        rf.HasError,
		Articles:        articles,
	})
}

// RSSArticle is an article of a feed. Keys parsed from the feed that are not known by the server (any other
// element of the item, e.g. "creator" for dc:creator) are kept in Extra.
//
// The server keeps every unknown element of an item under its local name, as text: an element named like a
// known key (e.g. <isRead>yes</isRead>) replaces its value. The decoding is lenient: isRead is read as the
// server reads it (a boolean, or a text that is true unless empty, "0" or "false", ignoring the case), and a
// known key whose value has another type (or a date that does not parse) leaves its field zero and is kept as
// text in Extra under its key; the encoding writes it back in place of the zero field.
type RSSArticle struct {
	// undocumented
	ID string `json:"id"` // Article ID (guid of the item, or its torrent URL or title when absent): use it with MarkRSSItemAsRead
	// undocumented
	Date time.Time `json:"-"` // Publication date (RFC 2822 on the wire, zero if unknown)
	// undocumented
	Title string `json:"title"` // Title of the article
	// undocumented
	Author string `json:"author,omitempty"` // Author of the article (empty if not provided)
	// undocumented
	Description string `json:"description,omitempty"` // Description of the article (HTML, empty if not provided)
	// undocumented
	TorrentURL string `json:"torrentURL"` // URL of the torrent (enclosure, magnet link or article link)
	// undocumented
	Link string `json:"link,omitempty"` // Link of the article (empty if not provided)
	// undocumented
	IsRead bool `json:"isRead,omitempty"` // True if the article was marked as read (the key is only sent once marked)
	// undocumented
	Extra map[string]string `json:"-"` // Other elements of the item, by element name
}

// rssDateLayouts are the RFC 2822 layouts the server writes (Qt::RFC2822Date, without then with the week day).
var rssDateLayouts = []string{"02 Jan 2006 15:04:05 -0700", time.RFC1123Z}

// parseRSSDate parses a date written by the server, an empty string is the zero time.Time.
func parseRSSDate(value string) (date time.Time, err error) {
	if value == "" {
		return
	}
	for _, layout := range rssDateLayouts {
		if date, err = time.Parse(layout, value); err == nil {
			return
		}
	}
	err = fmt.Errorf("unexpected RFC 2822 date %q: %w", value, err)
	return
}

// formatRSSDate is the reverse of parseRSSDate.
func formatRSSDate(date time.Time) string {
	if date.IsZero() {
		return ""
	}
	return date.Format(rssDateLayouts[0])
}

// rssText returns the text of a value of an article decoded with json.Decoder.UseNumber: a string as is, a
// null as empty, anything else as its JSON text.
func rssText(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	}
	text, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(text)
}

// rssBool reads a value as QVariant::toBool does (the way the server reads isRead): a boolean as is, a number
// true unless zero, a text true unless empty, "0" or "false" (ignoring the case); ok is false for any other
// type.
func rssBool(value any) (boolean, ok bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case nil:
		return false, true
	case string:
		lower := strings.ToLower(typed)
		return lower != "" && lower != "0" && lower != "false", true
	case json.Number:
		number, err := typed.Float64()
		return err == nil && number != 0, err == nil
	}
	return false, false
}

// UnmarshalJSON decodes the server wire format into the Go types of RSSArticle (units, timestamps, sentinel
// values), leniently (see RSSArticle).
func (ra *RSSArticle) UnmarshalJSON(data []byte) (err error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber() // numbers kept as written in Extra
	var all map[string]any
	if err = decoder.Decode(&all); err != nil {
		return
	}
	*ra = RSSArticle{}
	keep := func(key string, value any) {
		if ra.Extra == nil {
			ra.Extra = make(map[string]string, len(all))
		}
		ra.Extra[key] = rssText(value)
	}
	textFields := map[string]*string{
		"id": &ra.ID, "title": &ra.Title, "author": &ra.Author, "description": &ra.Description,
		"torrentURL": &ra.TorrentURL, "link": &ra.Link,
	}
	for key, value := range all {
		text, isText := value.(string)
		isText = isText || value == nil
		if field, isTextField := textFields[key]; isTextField {
			if isText {
				*field = text
			} else {
				keep(key, value)
			}
			continue
		}
		switch key {
		case "date":
			if date, dateErr := parseRSSDate(text); isText && dateErr == nil {
				ra.Date = date
			} else {
				keep(key, value)
			}
		case "isRead":
			if isRead, ok := rssBool(value); ok {
				ra.IsRead = isRead
			} else {
				keep(key, value)
			}
		default: // the other elements of the item
			keep(key, value)
		}
	}
	return
}

// MarshalJSON encodes RSSArticle back into the server wire format (the reverse of UnmarshalJSON): Extra is
// written for the keys the known fields leave empty.
func (ra RSSArticle) MarshalJSON() ([]byte, error) {
	type mask RSSArticle
	tmp := struct {
		mask
		// Custom marshaling
		Date string `json:"date"` // Publication date (RFC 2822)
	}{
		mask: mask(ra),
		Date: formatRSSDate(ra.Date),
	}
	if len(ra.Extra) == 0 {
		return json.Marshal(tmp)
	}
	// add the other elements of the item
	known, err := json.Marshal(tmp)
	if err != nil {
		return nil, err
	}
	var all map[string]any
	if err = json.Unmarshal(known, &all); err != nil {
		return nil, err
	}
	for key, value := range ra.Extra {
		if current, exists := all[key]; !exists || current == "" {
			all[key] = value
		}
	}
	return json.Marshal(all)
}

/*
	Mark as read
*/

// MarkRSSItemAsRead marks the articles of the RSS folder or feed itemPath as read, or only the article
// articleID (RSSArticle.ID) of the feed itemPath when articleID is not empty (an empty articleID marks the
// whole item). An empty itemPath is the root folder: every article of every feed is marked as read. An unknown
// item or article is silently ignored by the server.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#mark-as-read
func (c *Client) MarkRSSItemAsRead(ctx context.Context, itemPath, articleID string) (err error) {
	params := map[string]string{
		"itemPath": itemPath,
	}
	if articleID != "" {
		params["articleId"] = articleID
	}
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "markAsRead", params, nil)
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
	Refresh item
*/

// RefreshRSSItem refreshes a folder or feed (an empty itemPath, the root folder, refreshes every feed). An
// unknown item is silently ignored by the server.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#refresh-item
func (c *Client) RefreshRSSItem(ctx context.Context, itemPath string) (err error) {
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "refreshItem", map[string]string{
		"itemPath": itemPath,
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
	Set auto-downloading rule
*/

// RSSAutoDownloadingRule represents an auto-downloading rule for RSS feeds. A rule returned by
// GetRSSAutoDownloadingRules can be passed back to SetRSSAutoDownloadingRule unchanged, unless another client
// stored in its TorrentParams a value SetRSSAutoDownloadingRule refuses: a tag holding ",", a category the
// server can not store or holding a "\n" (the server keeps it in the rule, but drops it from the torrents the
// rule adds), a negative share limit other than the no limit and global limit sentinels, Diffie-Hellman
// parameters (SSLDHParams) that are not a "DH PARAMETERS" or "X9.42 DH PARAMETERS" PEM block (the server stores
// them as sent, unlike a certificate or a private key it cannot load, which it drops).
//
// The options of the added torrents are TorrentParams (`torrentParams`), which every v5 server reads and
// sends. The legacy keys the servers still send beside it (`savePath`, `assignedCategory`, `addPaused`,
// `torrentContentLayout`) only repeat a part of it and are ignored by the servers whenever `torrentParams` is
// sent: they are not mapped. A rule payload without `torrentParams` (an old rules file) is read as the server
// reads it, its legacy keys decoded into TorrentParams; the encoding writes TorrentParams only.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-auto-downloading-rule
type RSSAutoDownloadingRule struct {
	Enabled bool `json:"enabled"` // Whether the rule is enabled
	// undocumented
	Priority                  int       `json:"priority"`                  // Priority of the rule (rules are applied by ascending priority)
	MustContain               string    `json:"mustContain"`               // The substring that the torrent name must contain
	MustNotContain            string    `json:"mustNotContain"`            // The substring that the torrent name must not contain
	UseRegex                  bool      `json:"useRegex"`                  // Enable regex mode in "mustContain" and "mustNotContain"
	EpisodeFilter             string    `json:"episodeFilter"`             // Episode filter definition
	SmartFilter               bool      `json:"smartFilter"`               // Enable smart episode filter
	PreviouslyMatchedEpisodes []string  `json:"previouslyMatchedEpisodes"` // The list of episode IDs already matched by smart filter
	AffectedFeeds             []string  `json:"affectedFeeds"`             // The feed URLs the rule applied to
	IgnoreDays                int       `json:"ignoreDays"`                // Ignore subsequent rule matches for this number of days (0 to never ignore)
	LastMatch                 time.Time `json:"-"`                         // The rule last match time (RFC 2822 on the wire, zero if never)
	// undocumented
	TorrentParams *RSSTorrentParams `json:"torrentParams,omitempty"` // Options of the added torrents (save path, category, stopped, content layout, ...); nil: the server defaults
}

// rssRuleLegacyKeys are the keys of the legacy torrent options of a rule, read by the servers when
// `torrentParams` is absent (rss_autodownloadrule.cpp, AutoDownloadRule::fromJsonObject).
type rssRuleLegacyKeys struct {
	TorrentParams        optionalJSONValue `json:"torrentParams"`
	SavePath             optionalJSONValue `json:"savePath"`
	AssignedCategory     optionalJSONValue `json:"assignedCategory"`
	AddPaused            optionalJSONValue `json:"addPaused"`
	TorrentContentLayout optionalJSONValue `json:"torrentContentLayout"`
	CreateSubfolder      optionalJSONValue `json:"createSubfolder"` // older than torrentContentLayout
}

// torrentParams returns the torrent options the server builds from the legacy keys of a rule without
// `torrentParams`, nil when the rule has none of them (the server defaults).
func (legacy rssRuleLegacyKeys) torrentParams() (params *RSSTorrentParams) {
	var built RSSTorrentParams
	set := false
	if savePath, isString := legacy.SavePath.value.(string); isString {
		built.SavePath, set = String(savePath), true
		if savePath != "" { // a save path disables Automatic Torrent Management
			built.AutoTMM = Bool(false)
		}
	}
	if category, isString := legacy.AssignedCategory.value.(string); isString {
		built.Category, set = String(category), true
	}
	if stopped, isBool := legacy.AddPaused.value.(bool); isBool {
		built.Stopped, set = Bool(stopped), true
	}
	if legacy.TorrentContentLayout.present {
		if layout, isString := legacy.TorrentContentLayout.value.(string); isString && layout != "" {
			built.ContentLayout, set = ContentLayout(layout).Ptr(), true
		}
	} else if createSubfolder, isBool := legacy.CreateSubfolder.value.(bool); isBool {
		built.ContentLayout, set = ContentLayoutNoSubfolder.Ptr(), true
		if createSubfolder {
			built.ContentLayout = ContentLayoutOriginal.Ptr()
		}
	}
	if set {
		params = &built
	}
	return
}

// UnmarshalJSON decodes the server wire format into the Go types of RSSAutoDownloadingRule (units, timestamps,
// sentinel values). The legacy keys are read into TorrentParams when `torrentParams` is absent, as the server
// does; a `torrentParams` null is read as empty (the server defaults), as the server does.
func (rule *RSSAutoDownloadingRule) UnmarshalJSON(data []byte) (err error) {
	type mask RSSAutoDownloadingRule
	tmp := struct {
		*mask
		// Custom unmarshaling
		LastMatch string `json:"lastMatch"` // The rule last match time (RFC 2822), empty if never
	}{
		mask: (*mask)(rule),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	if rule.LastMatch, err = parseRSSDate(tmp.LastMatch); err != nil {
		err = fmt.Errorf("parsing lastMatch failed: %w", err)
		return
	}
	var legacy rssRuleLegacyKeys
	if err = json.Unmarshal(data, &legacy); err != nil {
		err = fmt.Errorf("decoding the legacy torrent options failed: %w", err)
		return
	}
	switch {
	case !legacy.TorrentParams.present:
		rule.TorrentParams = legacy.torrentParams()
	case rule.TorrentParams == nil: // null
		rule.TorrentParams = &RSSTorrentParams{}
	}
	return
}

// MarshalJSON encodes RSSAutoDownloadingRule back into the server wire format (the reverse of UnmarshalJSON:
// TorrentParams only, without the legacy keys; a nil TorrentParams is not sent, the server then applies its
// defaults).
func (rule RSSAutoDownloadingRule) MarshalJSON() ([]byte, error) {
	type mask RSSAutoDownloadingRule
	tmp := struct {
		mask
		// Custom marshaling
		LastMatch string `json:"lastMatch"` // The rule last match time (RFC 2822), empty if never
	}{
		mask:      mask(rule),
		LastMatch: formatRSSDate(rule.LastMatch),
	}
	return json.Marshal(tmp)
}

// TorrentOperatingMode is the operating mode of the torrents added by an RSS rule.
type TorrentOperatingMode string

const (
	TorrentOperatingModeAutoManaged TorrentOperatingMode = "AutoManaged" // The torrent follows the queueing system
	TorrentOperatingModeForced      TorrentOperatingMode = "Forced"      // The torrent is forced to start, ignoring the queueing system
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (tom TorrentOperatingMode) Ptr() *TorrentOperatingMode {
	return &tom
}

// RSSTorrentParams are the options of the torrents added by an RSS rule (`torrentParams` on the wire).
// Every field is optional: a nil field is not sent and the server applies its default. Printing it (String,
// GoString, any fmt verb) prints SSLPrivateKey as "[redacted]"; the JSON encoding is unchanged.
type RSSTorrentParams struct {
	Category *string  `json:"category,omitempty"`  // Category of the added torrents
	Tags     []string `json:"tags"`                // Tags of the added torrents (null when nil, accepted as no tag)
	SavePath *string  `json:"save_path,omitempty"` // Save path, empty for the default
	// undocumented
	UseDownloadPath          *bool                 `json:"use_download_path,omitempty"`   // Whether the download path is used, nil for the default
	DownloadPath             *string               `json:"download_path,omitempty"`       // Path of the incomplete torrents
	OperatingMode            *TorrentOperatingMode `json:"operating_mode,omitempty"`      // Operating mode (default TorrentOperatingModeAutoManaged)
	AddToTopOfQueue          *bool                 `json:"add_to_top_of_queue,omitempty"` // Add to the top of the queue, nil for the global setting
	Stopped                  *bool                 `json:"stopped,omitempty"`             // Add stopped, nil for the global setting
	StopCondition            *StopCondition        `json:"stop_condition,omitempty"`      // Stop condition, nil for the global setting
	SkipChecking             *bool                 `json:"skip_checking,omitempty"`       // Skip the hash check (qBittorrent ≤ 5.2, still accepted by qBittorrent ≥ 5.3 when SeedMode is absent)
	SeedMode                 *bool                 `json:"seed_mode,omitempty"`           // Add in seed mode, skipping the hash check (qBittorrent ≥ 5.3)
	ContentLayout            *ContentLayout        `json:"content_layout,omitempty"`      // Content layout, nil for the global setting
	AutoTMM                  *bool                 `json:"use_auto_tmm,omitempty"`        // Use Automatic Torrent Management, nil for the global setting
	UploadSpeedLimit         *Speed                `json:"-"`                             // Upload speed limit. UnlimitedSpeedLimit() if unlimited (-1 on the wire, a zero Speed is sent as -1 too), at most 2147483647 bytes/s
	DownloadSpeedLimit       *Speed                `json:"-"`                             // Download speed limit. UnlimitedSpeedLimit() if unlimited (-1 on the wire, a zero Speed is sent as -1 too), at most 2147483647 bytes/s
	RatioLimit               *float64              `json:"ratio_limit,omitempty"`         // Share ratio limit. NoRatioLimit means no limit, GlobalRatioLimit means use the global limit.
	SeedingTimeLimit         *time.Duration        `json:"-"`                             // Seeding time limit (whole minutes on the wire: below a minute is refused, 0 is reached at once). NoSeedingTimeLimit means no limit, GlobalSeedingTimeLimit means use the global limit.
	InactiveSeedingTimeLimit *time.Duration        `json:"-"`                             // Inactive seeding time limit (whole minutes on the wire: below a minute is refused, 0 is reached at once). NoSeedingTimeLimit means no limit, GlobalSeedingTimeLimit means use the global limit.
	ShareLimitAction         *ShareLimitAction     `json:"share_limit_action,omitempty"`  // Action taken when a share limit is reached
	ShareLimitsMode          *ShareLimitsMode      `json:"share_limits_mode,omitempty"`   // How the share limits combine (qBittorrent ≥ 5.3)
	SSLCertificate           *string               `json:"ssl_certificate,omitempty"`     // SSL certificate (PEM) of SSL torrents
	SSLPrivateKey            *string               `json:"ssl_private_key,omitempty"`     // SSL private key (PEM) of SSL torrents
	SSLDHParams              *string               `json:"ssl_dh_params,omitempty"`       // SSL Diffie-Hellman parameters (PEM, "DH PARAMETERS" or "X9.42 DH PARAMETERS" block) of SSL torrents
}

// UnmarshalJSON decodes the server wire format into the Go types of RSSTorrentParams (units, timestamps, sentinel values).
func (rtp *RSSTorrentParams) UnmarshalJSON(data []byte) (err error) {
	type mask RSSTorrentParams
	tmp := struct {
		*mask
		// Custom unmarshaling
		UploadLimit              *int64 `json:"upload_limit"`                // Upload speed limit (bytes/s), -1 if unlimited
		DownloadLimit            *int64 `json:"download_limit"`              // Download speed limit (bytes/s), -1 if unlimited
		SeedingTimeLimit         *int64 `json:"seeding_time_limit"`          // Seeding time limit (minutes), -1 no limit, -2 global limit
		InactiveSeedingTimeLimit *int64 `json:"inactive_seeding_time_limit"` // Inactive seeding time limit (minutes), -1 no limit, -2 global limit
	}{
		mask: (*mask)(rtp),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	rtp.UploadSpeedLimit = optionalSpeedFromLimit(tmp.UploadLimit)
	rtp.DownloadSpeedLimit = optionalSpeedFromLimit(tmp.DownloadLimit)
	rtp.SeedingTimeLimit = optionalMinutesToDuration(tmp.SeedingTimeLimit)
	rtp.InactiveSeedingTimeLimit = optionalMinutesToDuration(tmp.InactiveSeedingTimeLimit)
	return
}

// MarshalJSON encodes RSSTorrentParams back into the server wire format (the reverse of UnmarshalJSON).
func (rtp RSSTorrentParams) MarshalJSON() ([]byte, error) {
	type mask RSSTorrentParams
	tmp := struct {
		mask
		// Custom marshaling
		UploadLimit              *int64 `json:"upload_limit,omitempty"`                // Upload speed limit (bytes/s), -1 if unlimited
		DownloadLimit            *int64 `json:"download_limit,omitempty"`              // Download speed limit (bytes/s), -1 if unlimited
		SeedingTimeLimit         *int64 `json:"seeding_time_limit,omitempty"`          // Seeding time limit (minutes)
		InactiveSeedingTimeLimit *int64 `json:"inactive_seeding_time_limit,omitempty"` // Inactive seeding time limit (minutes)
	}{
		mask:                     mask(rtp),
		UploadLimit:              optionalSpeedToLimit(rtp.UploadSpeedLimit, speedLimitUnlimitedParameter),
		DownloadLimit:            optionalSpeedToLimit(rtp.DownloadSpeedLimit, speedLimitUnlimitedParameter),
		SeedingTimeLimit:         optionalDurationToMinutes(rtp.SeedingTimeLimit),
		InactiveSeedingTimeLimit: optionalDurationToMinutes(rtp.InactiveSeedingTimeLimit),
	}
	return json.Marshal(tmp)
}

// printMap prints the parameters that are set as a map of their JSON keys, the private key redacted.
func (rtp RSSTorrentParams) printMap(format string) string {
	var data map[string]any
	payload, err := json.Marshal(rtp)
	if err == nil {
		err = json.Unmarshal(payload, &data)
	}
	if err != nil {
		return fmt.Sprintf("qbtapi.RSSTorrentParams{unprintable: %v}", err)
	}
	if value, set := data[sslPrivateKeyParameter]; set && value != "" {
		data[sslPrivateKeyParameter] = redactedValue
	}
	return fmt.Sprintf(format, data)
}

// String prints the parameters that are set (the non nil fields, and Tags whether set or not) as a map of their JSON keys, SSLPrivateKey printed as
// "[redacted]" when not empty. Parameters the JSON encoding refuses (e.g. a NaN RatioLimit, which
// SetRSSAutoDownloadingRule refuses too) print a placeholder carrying the error. The JSON encoding is unchanged.
func (rtp RSSTorrentParams) String() string {
	return rtp.printMap("%v")
}

// GoString prints the parameters (%#v) as String does.
func (rtp RSSTorrentParams) GoString() string {
	return rtp.printMap("%+v")
}

// Format implements fmt.Formatter: every verb prints the redacted map of String (%#v the one of GoString), so that
// no verb prints the private key by reflection.
func (rtp RSSTorrentParams) Format(state fmt.State, verb rune) {
	formatRedacted(state, verb, rtp.String(), rtp.GoString())
}

// SetRSSAutoDownloadingRule creates or updates an auto-downloading rule. Its torrent options are
// rule.TorrentParams (nil: the server defaults). An empty ruleName is not refused: the server creates (or
// updates) a rule named "" (qBittorrent 5.0.0 to 5.0.3 trim the name first). TorrentParams are checked as by
// AddNewTorrents: a tag containing "," and a category the server can not store (a backslash, a leading or
// trailing "/", "//": the server drops them when the rule adds a torrent), or with a "\n", are refused, and
// so are the share limits the server would misread (a seeding time limit below a minute, read as 0 and reached at
// once; a negative limit other than the no limit and global limit sentinels; a ratio limit that is not a finite
// number), as by ShareLimits, a speed limit above 2147483647 bytes/s, and SSL parameters that are not PEM encoded
// as TorrentSSLParameters requires them (the server drops a certificate or a private key it cannot load, and
// stores the Diffie-Hellman parameters as sent; "", no SSL parameters, is accepted). A SkipChecking or SeedMode set alone is sent in
// both keys (qBittorrent ≤ 5.2 reads skip_checking, ≥ 5.3 seed_mode). Priority and IgnoreDays beyond a 32 bits
// int (read as 0 by the server) are refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-auto-downloading-rule
func (c *Client) SetRSSAutoDownloadingRule(ctx context.Context, ruleName string, rule RSSAutoDownloadingRule) (err error) {
	// the server reads them as 32 bits ints (QJsonValue::toInt): 0 beyond
	if err = checkInt32Parameter("Priority", int64(rule.Priority)); err != nil {
		return
	}
	if err = checkInt32Parameter("IgnoreDays", int64(rule.IgnoreDays)); err != nil {
		return
	}
	if rule.TorrentParams != nil {
		for name, limit := range map[string]*Speed{"UploadSpeedLimit": rule.TorrentParams.UploadSpeedLimit, "DownloadSpeedLimit": rule.TorrentParams.DownloadSpeedLimit} {
			if limit == nil {
				continue
			}
			if _, err = speedLimitParameter(*limit); err != nil {
				err = fmt.Errorf("invalid TorrentParams.%s: %w", name, err)
				return
			}
		}
		if err = validateTags(rule.TorrentParams.Tags); err != nil {
			err = fmt.Errorf("invalid TorrentParams.Tags: %w", err)
			return
		}
		if rule.TorrentParams.Category != nil {
			if err = validateCategoryName(*rule.TorrentParams.Category); err != nil {
				err = fmt.Errorf("invalid TorrentParams.Category: %w", err)
				return
			}
		}
		if rule.TorrentParams.RatioLimit != nil {
			if err = validateRatioLimit(*rule.TorrentParams.RatioLimit); err != nil {
				err = fmt.Errorf("invalid TorrentParams.RatioLimit: %w", err)
				return
			}
		}
		for name, limit := range map[string]*time.Duration{"SeedingTimeLimit": rule.TorrentParams.SeedingTimeLimit, "InactiveSeedingTimeLimit": rule.TorrentParams.InactiveSeedingTimeLimit} {
			if limit == nil {
				continue
			}
			if err = validateSeedingTimeLimit(*limit); err != nil {
				err = fmt.Errorf("invalid TorrentParams.%s: %w", name, err)
				return
			}
		}
		// as TorrentSSLParameters, but for "" (no SSL parameters: the value the server sends back)
		for _, value := range []struct {
			name       string
			pem        *string
			blockTypes []string
		}{
			{"SSLCertificate", rule.TorrentParams.SSLCertificate, sslCertificateBlockTypes},
			{"SSLPrivateKey", rule.TorrentParams.SSLPrivateKey, nil},
			{"SSLDHParams", rule.TorrentParams.SSLDHParams, sslDHParamsBlockTypes},
		} {
			if value.pem == nil || *value.pem == "" {
				continue
			}
			if err = validateSSLPEM(value.name, *value.pem, value.blockTypes); err != nil {
				err = fmt.Errorf("invalid TorrentParams: %w", err)
				return
			}
		}
		// qBittorrent ≤ 5.2 reads skip_checking, ≥ 5.3 seed_mode (skip_checking when absent): a value set in one of
		// them only (a rule read from another version) is sent in both, as by AddNewTorrentsOptions.SkipChecking
		params := *rule.TorrentParams
		if params.SeedMode == nil {
			params.SeedMode = params.SkipChecking
		} else if params.SkipChecking == nil {
			params.SkipChecking = params.SeedMode
		}
		rule.TorrentParams = &params
	}
	ruleJSON, err := json.Marshal(rule)
	if err != nil {
		err = fmt.Errorf("marshaling rule failed: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "setRule", map[string]string{
		"ruleName": ruleName,
		"ruleDef":  string(ruleJSON),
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
	Rename auto-downloading rule
*/

// RenameRSSAutoDownloadingRule renames an existing auto-downloading rule. The server reports no error: an
// unknown rule or an existing new name is silently ignored (read the rules back to check). qBittorrent 5.0.0
// to 5.0.3 trim both names.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#rename-auto-downloading-rule
func (c *Client) RenameRSSAutoDownloadingRule(ctx context.Context, ruleName, newRuleName string) (err error) {
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "renameRule", map[string]string{
		"ruleName":    ruleName,
		"newRuleName": newRuleName,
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
	Remove auto-downloading rule
*/

// DeleteRSSAutoDownloadingRule deletes an auto-downloading rule (rss/removeRule). An unknown rule is silently
// ignored by the server. qBittorrent 5.0.0 to 5.0.3 trim the name.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#remove-auto-downloading-rule
func (c *Client) DeleteRSSAutoDownloadingRule(ctx context.Context, ruleName string) (err error) {
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "removeRule", map[string]string{
		"ruleName": ruleName,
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
	Get all auto-downloading rules
*/

// GetRSSAutoDownloadingRules returns every auto-downloading rule, keyed by rule name (rss/rules).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-all-auto-downloading-rules
func (c *Client) GetRSSAutoDownloadingRules(ctx context.Context) (rules map[string]RSSAutoDownloadingRule, err error) {
	req, err := c.requestBuild(ctx, "GET", rssAPIName, "rules", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &rules, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Get all articles matching a rule
*/

// GetRSSArticlesMatchingRule returns the articles matching a rule, their titles grouped by feed name
// (rss/matchingArticles): the name of the feed (the last segment of its path), not its URL nor its path, so
// two feeds of the rule with the same name in different folders share one key (the last one replacing the
// other). The feeds without a match are left out, the Enabled flag of the rule is ignored, and an unknown rule
// gives an empty map, not an error.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-all-articles-matching-a-rule
func (c *Client) GetRSSArticlesMatchingRule(ctx context.Context, ruleName string) (articles map[string][]string, err error) {
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "matchingArticles", map[string]string{
		"ruleName": ruleName,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &articles, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Feed settings (not documented in the wiki)
*/

// SetRSSFeedURL changes the URL of the feed at feedPath. An unknown feed or a URL already used by another
// feed gives a 409 HTTPError. qBittorrent 5.0.0 to 5.0.3 trim the path and the URL.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) SetRSSFeedURL(ctx context.Context, feedPath, feedURL string) (err error) {
	if feedPath == "" || feedURL == "" {
		err = errors.New("feedPath and feedURL can't be empty")
		return
	}
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "setFeedURL", map[string]string{
		"path": feedPath,
		"url":  feedURL,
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

// SetRSSFeedRefreshInterval sets the refresh interval of the feed at feedPath (whole seconds, truncated: 1 second
// at least, at most math.MaxInt32 seconds, about 68 years, the server would overflow a longer one);
// 0 makes the feed use the global interval (ApplicationPreferences.RSSRefreshInterval). It is read back
// through RSSFeed.RefreshInterval. An unknown feed gives a 409 HTTPError, older servers a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.2).
func (c *Client) SetRSSFeedRefreshInterval(ctx context.Context, feedPath string, interval time.Duration) (err error) {
	if feedPath == "" {
		err = errors.New("feedPath can't be empty")
		return
	}
	if err = validateRefreshInterval(interval); err != nil {
		return
	}
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "setFeedRefreshInterval", map[string]string{
		"path":            feedPath,
		"refreshInterval": strconv.FormatInt(int64(interval/time.Second), 10),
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
	Clone auto-downloading rule (not documented in the wiki)
*/

// CloneRSSAutoDownloadingRule copies the auto-downloading rule sourceName as a new rule cloneName. The clone is
// disabled (Enabled false) and has no match (no LastMatch nor PreviouslyMatchedEpisodes: once enabled, it
// matches the articles its source already matched); the rest is copied. The server reports no error (an unknown
// source or an existing clone name is silently ignored): read the rules back to check. Empty names are not
// refused: the server clones the rule named "" or into a rule named "" (see SetRSSAutoDownloadingRule). Older
// servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24056).
func (c *Client) CloneRSSAutoDownloadingRule(ctx context.Context, sourceName, cloneName string) (err error) {
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "cloneRule", map[string]string{
		"sourceName": sourceName,
		"cloneName":  cloneName,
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
	Export / import auto-downloading rules (not documented in the wiki)
*/

// ExportRSSAutoDownloadingRules returns the auto-downloading rules as a JSON rules file (the
// "rss-downloader-rules.json" document of the WebUI, an object keyed by rule name), suitable for
// ImportRSSAutoDownloadingRules on this or another server. Use GetRSSAutoDownloadingRules for typed rules.
// Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24842).
func (c *Client) ExportRSSAutoDownloadingRules(ctx context.Context) (rulesFile []byte, err error) {
	req, err := c.requestBuild(ctx, "GET", rssAPIName, "exportRules", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &rulesFile, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// ImportRSSAutoDownloadingRules imports a JSON rules file (see ExportRSSAutoDownloadingRules): its rules are
// added, replacing the existing rules of the same name. A file the server cannot parse gives a 400 HTTPError,
// older servers a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24842).
func (c *Client) ImportRSSAutoDownloadingRules(ctx context.Context, rulesFile []byte) (err error) {
	if !json.Valid(rulesFile) {
		err = errors.New("rulesFile is not a valid JSON document")
		return
	}
	var payload bytes.Buffer
	mp := multipart.NewWriter(&payload)
	part, err := mp.CreateFormFile("rules", "rss-downloader-rules.json")
	if err != nil {
		err = fmt.Errorf("creating rules form file failed: %w", err)
		return
	}
	if _, err = part.Write(rulesFile); err != nil {
		err = fmt.Errorf("writing rules form file failed: %w", err)
		return
	}
	if err = mp.Close(); err != nil {
		err = fmt.Errorf("closing multipart writer failed: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", rssAPIName, "importRules", nil, &payload)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	req.Header.Set(contentTypeHeader, mp.FormDataContentType())
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}
