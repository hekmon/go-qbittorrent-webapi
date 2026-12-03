package qbtapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/cunits/v3"
)

/*
	Torrent creator (not documented in the wiki)
*/

const (
	torrentCreatorAPIName = "torrentcreator"
	// torrentCreatorURLListSeparator separates the trackers and the URL seeds of a task (an empty tracker
	// entry starts a new tracker tier, see trackerTiersToList).
	torrentCreatorURLListSeparator = "|"
	// torrentCreatorTextDateLayout is the Qt::TextDate format of the task times sent by qBittorrent ≤ 5.2.
	torrentCreatorTextDateLayout = "Mon Jan _2 15:04:05 2006"
)

// TorrentFormat is the format of a created torrent (servers built with libtorrent ≥ 2.0).
type TorrentFormat string

const (
	TorrentFormatV1     TorrentFormat = "v1"     // BitTorrent v1 only
	TorrentFormatV2     TorrentFormat = "v2"     // BitTorrent v2 only
	TorrentFormatHybrid TorrentFormat = "hybrid" // Hybrid v1 + v2 (the server default)
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (tf TorrentFormat) Ptr() *TorrentFormat {
	return &tf
}

// TorrentCreatorTaskStatus is the status of a torrent creation task.
type TorrentCreatorTaskStatus string

const (
	TorrentCreatorTaskQueued   TorrentCreatorTaskStatus = "Queued"   // Waiting for a free slot
	TorrentCreatorTaskRunning  TorrentCreatorTaskStatus = "Running"  // Hashing the source files
	TorrentCreatorTaskFinished TorrentCreatorTaskStatus = "Finished" // The torrent file is ready
	TorrentCreatorTaskFailed   TorrentCreatorTaskStatus = "Failed"   // The creation failed (see ErrorMessage)
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (tcts TorrentCreatorTaskStatus) Ptr() *TorrentCreatorTaskStatus {
	return &tcts
}

/*
	Add task
*/

// TorrentCreatorTaskOptions are the parameters of a torrent creation task (not documented in the wiki).
// Only SourcePath is required; nil fields take the server default. Some options depend on the libtorrent
// version the server is built with: Format (libtorrent ≥ 2.0) or OptimizeAlignment / PaddedFileSizeLimit
// (libtorrent 1.2); the others are ignored by the server.
//
// URL encoding: the library percent-encodes the characters a URI cannot contain (spaces, non ASCII characters,
// "|", ...) in Trackers and WebSeeds, which gives the same URLs. qBittorrent ≥ 5.2 decodes the percent-escapes
// of these URLs once more and stores the URLs as given; qBittorrent 5.0 and 5.1 do not and store them in their
// percent-encoded form (e.g. "caf%C3%A9" for "café"). Because of that second decoding, a URL already
// containing a percent-escape (e.g. %2B) gets it decoded by qBittorrent ≥ 5.2 (stored with "+").
type TorrentCreatorTaskOptions struct {
	SourcePath          string         // File or folder to create the torrent from (absolute path on the server)
	TorrentFilePath     *string        // Where the server saves the .torrent file; nil: a temporary file of the server (<temp dir>/.qBittorrent/file_.XXXXXX), only removed when the server exits
	PieceSize           *cunits.Bits   // Piece size, nil or 0 for automatic (e.g. qbtapi.Bits(cunits.ImportInBytes(262144))), at most 2147483647 bytes
	Private             *bool          // True creates a private torrent (default false)
	StartSeeding        *bool          // True adds the created torrent to the session (default true when TorrentFilePath is nil)
	Comment             *string        // Torrent comment
	Source              *string        // Torrent source field (ignored by qBittorrent 5.0.0 to 5.0.2, which write the comment in it instead; fixed in 5.0.3)
	Trackers            [][]string     // Tracker URLs by tier, as for AddTorrentTrackers: the URLs of Trackers[i] get tier i (an empty Trackers[i] only skips tier i); see the URL encoding note above
	WebSeeds            []string       // Web seed URLs, see the URL encoding note above
	Format              *TorrentFormat // Torrent format (libtorrent ≥ 2.0, default hybrid)
	OptimizeAlignment   *bool          // True reorders the files to start as many as possible on a piece boundary, and adds the pad files of PaddedFileSizeLimit (libtorrent 1.2, default true): the files of the torrent are then not in the order of the source folder
	PaddedFileSizeLimit *int           // With OptimizeAlignment, the files bigger than this many bytes are aligned on a piece boundary with pad files: 0 aligns every file, -1 (the default) adds no pad file (libtorrent 1.2); at most 2147483647
	IgnoreDotfiles      *bool          // True skips the files and folders starting with a dot (qBittorrent ≥ 5.3, default true; older servers always skip them, whatever IgnoreDotfiles: on Windows, the entries with the hidden attribute instead, dotfiles in folders included)
}

func (o TorrentCreatorTaskOptions) getLowLevelRepr() (parameters map[string]string, err error) {
	if o.SourcePath == "" {
		err = errors.New("SourcePath can't be empty")
		return
	}
	// the server reads both as 32 bits ints and silently uses its default for a bigger value (Utils::String::parseInt)
	if o.PieceSize != nil {
		if err = checkInt32Parameter("PieceSize (bytes)", bitsToBytes(*o.PieceSize)); err != nil {
			return
		}
	}
	if o.PaddedFileSizeLimit != nil {
		if err = checkInt32Parameter("PaddedFileSizeLimit", int64(*o.PaddedFileSizeLimit)); err != nil {
			return
		}
	}
	parameters = map[string]string{"sourcePath": o.SourcePath}
	if o.TorrentFilePath != nil {
		parameters["torrentFilePath"] = *o.TorrentFilePath
	}
	if o.PieceSize != nil {
		parameters["pieceSize"] = strconv.FormatInt(bitsToBytes(*o.PieceSize), 10)
	}
	if o.Private != nil {
		parameters["private"] = strconv.FormatBool(*o.Private)
	}
	if o.StartSeeding != nil {
		parameters["startSeeding"] = strconv.FormatBool(*o.StartSeeding)
	}
	if o.Comment != nil {
		parameters["comment"] = *o.Comment
	}
	if o.Source != nil {
		parameters["source"] = *o.Source
	}
	trackers, err := trackerTiersToList(o.Trackers)
	if err != nil {
		err = fmt.Errorf("invalid Trackers: %w", err)
		return
	}
	for key, urls := range map[string][]string{"trackers": trackers, "urlSeeds": o.WebSeeds} {
		if len(urls) == 0 {
			continue
		}
		// "|" (the separator) is escaped too
		escaped := make([]string, len(urls))
		for index, u := range urls {
			escaped[index] = escapeURLInvalidCharacters(u)
		}
		parameters[key] = strings.Join(escaped, torrentCreatorURLListSeparator)
	}
	if o.Format != nil {
		parameters["format"] = string(*o.Format)
	}
	if o.OptimizeAlignment != nil {
		parameters["optimizeAlignment"] = strconv.FormatBool(*o.OptimizeAlignment)
	}
	if o.PaddedFileSizeLimit != nil {
		parameters["paddedFileSizeLimit"] = strconv.Itoa(*o.PaddedFileSizeLimit)
	}
	if o.IgnoreDotfiles != nil {
		parameters["ignoreDotfiles"] = strconv.FormatBool(*o.IgnoreDotfiles)
	}
	return
}

// trackerTiersToList flattens tracker tiers into the list of the torrent creator: an empty entry starts the
// next tier (trailing empty tiers are dropped). An empty (or blank) URL is refused: it would start a tier.
func trackerTiersToList(tiers [][]string) (list []string, err error) {
	for tier, urls := range tiers {
		if tier > 0 {
			list = append(list, "")
		}
		for _, trackerURL := range urls {
			if strings.TrimSpace(trackerURL) == "" {
				err = fmt.Errorf("empty tracker URL in tier %d", tier)
				return
			}
			list = append(list, trackerURL)
		}
	}
	// trailing separators only make empty tiers
	for len(list) > 0 && list[len(list)-1] == "" {
		list = list[:len(list)-1]
	}
	return
}

// trackerTiersFromList is the reverse of trackerTiersToList: nil when the list has no URL (the server sends
// [""] for a task without tracker), trailing empty tiers dropped.
func trackerTiersFromList(list []string) (tiers [][]string) {
	current := []string{}
	for _, entry := range list {
		if entry == "" {
			tiers = append(tiers, current)
			current = []string{}
			continue
		}
		current = append(current, entry)
	}
	tiers = append(tiers, current)
	for len(tiers) > 0 && len(tiers[len(tiers)-1]) == 0 {
		tiers = tiers[:len(tiers)-1]
	}
	if len(tiers) == 0 {
		tiers = nil
	}
	return
}

// AddTorrentCreatorTask starts the asynchronous creation of a torrent and returns the task ID. Follow it with
// GetTorrentCreatorTask, fetch the result with GetTorrentCreatorTaskFile and remove the task with
// DeleteTorrentCreatorTask. The server keeps 256 tasks at most (its TorrentCreator\Manager\MaxTasks setting): a
// new task beyond removes finished tasks to make room, whose IDs then give a 404 HTTPError (which ones is not
// specified: the server orders its tasks by their state when added, never updated; in practice the most recently
// added finished one, on every v5 version), and 256 unfinished tasks give a 409 HTTPError. Fetch the file of a
// finished task and delete the tasks you no longer need before adding more. An invalid source is not reported
// here: the task fails (TorrentCreatorTaskFailed).
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) AddTorrentCreatorTask(ctx context.Context, options TorrentCreatorTaskOptions) (taskID string, err error) {
	parameters, err := options.getLowLevelRepr()
	if err != nil {
		err = fmt.Errorf("invalid options: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentCreatorAPIName, "addTask", parameters, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var result struct {
		TaskID string `json:"taskID"`
	}
	if err = c.requestExecute(req, &result, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	if result.TaskID == "" {
		err = errors.New("the server returned no task ID")
		return
	}
	taskID = result.TaskID
	return
}

/*
	Status
*/

// TorrentCreatorTask is the status of a torrent creation task (not documented in the wiki).
//
// Task times: qBittorrent ≥ 5.3 sends Unix timestamps (exact). qBittorrent ≤ 5.2 sends the wall-clock time of
// the server in its own local time zone, without zone nor offset (Qt::TextDate, second precision), and no
// endpoint exposes that zone: the times are read as UTC, so they are off by the UTC offset of the server
// (e.g. 9 hours ahead for a server in Japan) unless it runs in UTC, as the official Docker image does unless
// /etc/localtime is mounted. The durations between the times are right (except across a daylight saving time
// change). A caller who knows the server zone can rebuild a time with time.Date(t.Year(), t.Month(), t.Day(),
// t.Hour(), t.Minute(), t.Second(), 0, loc); comparing TimeAdded with the time of the AddTorrentCreatorTask
// call gives an estimate of the offset.
type TorrentCreatorTask struct {
	ID                  string                   `json:"taskID"`                        // Task ID
	Status              TorrentCreatorTaskStatus `json:"status"`                        // Task status
	SourcePath          string                   `json:"sourcePath"`                    // Source file or folder
	TorrentFilePath     string                   `json:"torrentFilePath,omitempty"`     // Where the .torrent file is also saved, empty if not requested
	PieceSize           cunits.Bits              `json:"-"`                             // Requested piece size (0 for automatic), the actual one once finished
	Private             bool                     `json:"private"`                       // True for a private torrent
	Comment             string                   `json:"comment,omitempty"`             // Torrent comment
	Source              string                   `json:"source,omitempty"`              // Torrent source field (qBittorrent 5.0.0 to 5.0.2 store the comment here, whatever the requested source: fixed in 5.0.3)
	Trackers            [][]string               `json:"-"`                             // Tracker URLs by tier (Trackers[i] are the URLs of tier i), nil when none (on the wire: a flat list where an empty entry starts the next tier; the server sends [""] when none)
	WebSeeds            []string                 `json:"urlSeeds,omitempty"`            // Web seed URLs, nil when none (the server sends [""] then)
	Format              *TorrentFormat           `json:"format,omitempty"`              // Torrent format (servers built with libtorrent ≥ 2.0)
	OptimizeAlignment   *bool                    `json:"optimizeAlignment,omitempty"`   // True if files are aligned on pieces (servers built with libtorrent 1.2)
	PaddedFileSizeLimit *int                     `json:"paddedFileSizeLimit,omitempty"` // Alignment size threshold in bytes, 0 for every file, -1 for no pad file (servers built with libtorrent 1.2, see TorrentCreatorTaskOptions)
	IgnoreDotfiles      *bool                    `json:"ignoreDotfiles,omitempty"`      // True if dotfiles are skipped (qBittorrent ≥ 5.3; older servers always skip them, see TorrentCreatorTaskOptions)
	Progress            float64                  `json:"progress,omitempty"`            // Progress in percent while running
	ErrorMessage        string                   `json:"errorMessage,omitempty"`        // Failure reason
	TimeAdded           time.Time                `json:"-"`                             // Time the task was added (qBittorrent ≤ 5.2: server local time read as UTC, see above)
	TimeStarted         time.Time                `json:"-"`                             // Time the task started, zero if not yet (qBittorrent ≤ 5.2: server local time read as UTC)
	TimeFinished        time.Time                `json:"-"`                             // Time the task finished, zero if not yet (qBittorrent ≤ 5.2: server local time read as UTC)
}

// parseTorrentCreatorTime decodes a task time: a Unix timestamp (qBittorrent ≥ 5.3) or a Qt::TextDate
// string in the server local time (qBittorrent ≤ 5.2, read as UTC since it carries no zone and the API exposes
// none, see TorrentCreatorTask). nil is zero.
func parseTorrentCreatorTime(value any) (t time.Time, err error) {
	switch v := value.(type) {
	case nil:
	case float64:
		t = timeFromUnix(int64(v))
	case string:
		if v == "" {
			return
		}
		if t, err = time.Parse(torrentCreatorTextDateLayout, v); err != nil {
			err = fmt.Errorf("parsing time %q failed: %w", v, err)
		}
	default:
		err = fmt.Errorf("unexpected time value %v", value)
	}
	return
}

// UnmarshalJSON implements json.Unmarshaler (piece size in bytes, times in either server format).
func (tct *TorrentCreatorTask) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentCreatorTask
	tmp := struct {
		*mask
		PieceSize    int64    `json:"pieceSize"`
		Trackers     []string `json:"trackers"` // flat list, an empty entry starts the next tier
		TimeAdded    any      `json:"timeAdded"`
		TimeStarted  any      `json:"timeStarted"`
		TimeFinished any      `json:"timeFinished"`
	}{
		mask: (*mask)(tct),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	tct.PieceSize = bitsFromBytes(tmp.PieceSize)
	tct.Trackers = trackerTiersFromList(tmp.Trackers)
	// the server splits an empty list into [""]: an empty URL is no web seed
	if tct.WebSeeds = slices.DeleteFunc(tct.WebSeeds, func(webSeed string) bool { return webSeed == "" }); len(tct.WebSeeds) == 0 {
		tct.WebSeeds = nil
	}
	if tct.TimeAdded, err = parseTorrentCreatorTime(tmp.TimeAdded); err != nil {
		return
	}
	if tct.TimeStarted, err = parseTorrentCreatorTime(tmp.TimeStarted); err != nil {
		return
	}
	tct.TimeFinished, err = parseTorrentCreatorTime(tmp.TimeFinished)
	return
}

// MarshalJSON implements json.Marshaler, writing the times as Unix timestamps (the qBittorrent ≥ 5.3 format,
// started / finished omitted while zero).
func (tct TorrentCreatorTask) MarshalJSON() ([]byte, error) {
	type mask TorrentCreatorTask
	tmp := struct {
		mask
		PieceSize    int64    `json:"pieceSize"`
		Trackers     []string `json:"trackers,omitempty"` // flat list, an empty entry starts the next tier
		TimeAdded    int64    `json:"timeAdded"`
		TimeStarted  *int64   `json:"timeStarted,omitempty"`
		TimeFinished *int64   `json:"timeFinished,omitempty"`
	}{
		mask:      mask(tct),
		PieceSize: bitsToBytes(tct.PieceSize),
		TimeAdded: timeToUnix(tct.TimeAdded, timeNeverWireValue),
	}
	// the tiers were checked when decoded or built by the caller: an invalid URL is written as is
	for tier, urls := range tct.Trackers {
		if tier > 0 {
			tmp.Trackers = append(tmp.Trackers, "")
		}
		tmp.Trackers = append(tmp.Trackers, urls...)
	}
	if !tct.TimeStarted.IsZero() {
		tmp.TimeStarted = Int64(tct.TimeStarted.Unix())
	}
	if !tct.TimeFinished.IsZero() {
		tmp.TimeFinished = Int64(tct.TimeFinished.Unix())
	}
	return json.Marshal(tmp)
}

// GetTorrentCreatorTasks returns the status of every torrent creation task.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetTorrentCreatorTasks(ctx context.Context) (tasks []TorrentCreatorTask, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentCreatorAPIName, "status", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &tasks, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// GetTorrentCreatorTask returns the status of a torrent creation task. An unknown task gives a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetTorrentCreatorTask(ctx context.Context, taskID string) (task TorrentCreatorTask, err error) {
	if taskID == "" {
		err = errors.New("taskID can't be empty")
		return
	}
	req, err := c.requestBuild(ctx, "GET", torrentCreatorAPIName, "status", map[string]string{"taskID": taskID}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var tasks []TorrentCreatorTask
	if err = c.requestExecute(req, &tasks, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	if len(tasks) != 1 {
		err = fmt.Errorf("the server returned %d tasks instead of 1", len(tasks))
		return
	}
	task = tasks[0]
	return
}

/*
	Torrent file
*/

// GetTorrentCreatorTaskFile returns the .torrent file created by a finished task. An unknown task gives a
// 404 HTTPError, an unfinished or failed one a 409 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetTorrentCreatorTaskFile(ctx context.Context, taskID string) (torrentFile []byte, err error) {
	if taskID == "" {
		err = errors.New("taskID can't be empty")
		return
	}
	req, err := c.requestBuild(ctx, "GET", torrentCreatorAPIName, "torrentFile", map[string]string{"taskID": taskID}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &torrentFile, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Delete task
*/

// DeleteTorrentCreatorTask removes a torrent creation task. An unknown task gives a 404 HTTPError.
// The .torrent file the task wrote stays on the server: TorrentCreatorTaskOptions.TorrentFilePath, or the
// temporary file used without it (removed by the server only when it exits, every v5 version).
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) DeleteTorrentCreatorTask(ctx context.Context, taskID string) (err error) {
	if taskID == "" {
		err = errors.New("taskID can't be empty")
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentCreatorAPIName, "deleteTask", map[string]string{"taskID": taskID}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}
