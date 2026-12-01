package qbtapi_test

// Documentation examples: each function mirrors a code snippet of README.md (keep them identical in
// substance). They have no "Output:" comment, so `go test` and `go vet` compile them but never run them:
// no server is needed.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	qbtapi "github.com/hekmon/go-qbittorrent-webapi/v2"
)

// exampleClient builds the client the snippets start from (README: "Usage").
func exampleClient() (ctx context.Context, client *qbtapi.Client) {
	endpoint, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		panic(err)
	}
	if client, err = qbtapi.New(endpoint, qbtapi.PasswordAuth("admin", "password")); err != nil {
		panic(err)
	}
	return context.Background(), client
}

// README: "Usage".
func Example() {
	ctx := context.Background() // bound the calls of a long running program with deadlines (context.WithTimeout)
	// Parse endpoint
	endpoint, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		panic(err)
	}
	client, err := qbtapi.New(endpoint, qbtapi.PasswordAuth("admin", "password"))
	if err != nil {
		panic(err)
	}
	defer func() {
		// Logout when done to clear the session on the server side (no error without a session)
		if err = client.Logout(ctx); err != nil {
			panic(err)
		}
	}()

	// Get versions
	appVersion, err := client.GetApplicationVersion(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent application version: %s\n", appVersion)
	apiVersion, err := client.GetAPIVersion(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent API version: %s (supported: %s and newer, tested up to %s)\n",
		apiVersion, qbtapi.MinSupportedWebAPIVersion, qbtapi.LatestTestedWebAPIVersion)
	if !appVersion.AtLeast(qbtapi.MinSupportedQBittorrentVersion) { // compares the numbers, not the strings
		fmt.Println("this qBittorrent is older than the oldest supported release")
	}
	buildInfos, err := client.GetBuildInfo(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent build info: %+v\n", buildInfos)

	// App prefs (only the fields set are sent: the others keep their value)
	appPrefs, err := client.GetApplicationPreferences(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("default save path: %s, queueing: %t\n", *appPrefs.SavePath, *appPrefs.QueueingEnabled)
	err = client.SetApplicationPreferences(ctx, qbtapi.ApplicationPreferences{
		QueueingEnabled: qbtapi.Bool(true),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("Prefs set.")
	defer func() {
		// Restore the preference changed above (before the deferred Logout)
		err = client.SetApplicationPreferences(ctx, qbtapi.ApplicationPreferences{QueueingEnabled: appPrefs.QueueingEnabled})
		if err != nil {
			panic(err)
		}
	}()

	// Torrents listing
	torrents, err := client.GetTorrentList(ctx, &qbtapi.TorrentListFilters{
		State: qbtapi.FilterStateActive.Ptr(),
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("%d active torrents:\n", len(torrents))
	for _, torrent := range torrents {
		fmt.Printf("\t * %+v\n", torrent)
	}

	// Add torrents
	files, err := qbtapi.ReadTorrentFiles([]string{"/mnt/d/Downloads/ubuntu-25.04-desktop-amd64.iso.torrent"})
	if err != nil {
		panic(err)
	}
	trURL, err := url.Parse("https://releases.ubuntu.com/25.04/ubuntu-25.04-live-server-amd64.iso.torrent")
	if err != nil {
		panic(err)
	}
	const exampleTag = "qbtapi-example" // marks the torrents added here
	result, err := client.AddNewTorrents(ctx, files, []*url.URL{trURL}, &qbtapi.AddNewTorrentsOptions{
		Stopped:       qbtapi.Bool(true),
		ContentLayout: qbtapi.ContentLayoutSubfolder.Ptr(),
		Tags:          []string{exampleTag},
	})
	if err != nil {
		panic(err)
	}
	// the summary is only filled by qBittorrent >= 5.2 (older servers stay at zero values)
	fmt.Printf("torrents added: %d added, %d pending, %d failed\n", result.SuccessCount, result.PendingCount, result.FailureCount)
	time.Sleep(3 * time.Second) // the torrent added by URL is downloaded asynchronously

	// Delete the torrents added above (and only them), with their files
	torrents, err = client.GetTorrentList(ctx, &qbtapi.TorrentListFilters{Tag: qbtapi.String(exampleTag)})
	if err != nil {
		panic(err)
	}
	hashes := make([]string, len(torrents))
	for index, torrent := range torrents {
		hashes[index] = torrent.Hash
	}
	if len(hashes) > 0 {
		if err = client.DeleteTorrents(ctx, hashes, true); err != nil {
			panic(err)
		}
	}
	if err = client.DeleteTags(ctx, []string{exampleTag}); err != nil {
		panic(err)
	}
	fmt.Printf("Deleted %d torrents\n", len(hashes))

	// etc...
}

// README: "Authentication".
func Example_authentication() {
	endpoint, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		panic(err)
	}

	// pick one
	auth := qbtapi.PasswordAuth("admin", "password") // password (cookie session, automatic login)
	auth = qbtapi.APIKeyAuth("qbt_...")              // WebUI API key (qBittorrent >= 5.2)
	auth = qbtapi.BasicAuth("admin", "password")     // HTTP Basic credentials (qBittorrent >= 5.2)
	auth = qbtapi.NoAuth()                           // server side authentication bypass

	client, err := qbtapi.New(endpoint, auth)
	if err != nil {
		panic(err)
	}
	fmt.Println(client) // never prints the password or the key
}

// README: "Optional fields".
func Example_optionalFields() {
	ctx, client := exampleClient()

	prefs := qbtapi.ApplicationPreferences{
		SavePath:         qbtapi.String("/downloads"),
		MaxActiveUploads: qbtapi.Int(3),
		QueueingEnabled:  qbtapi.Bool(true),
	}
	if err := client.SetApplicationPreferences(ctx, prefs); err != nil {
		panic(err)
	}
}

// README: "Share limits".
func Example_shareLimits() {
	ctx, client := exampleClient()
	hash := "8c212779b4abde7c6bc608063a0d008b7e40ce32"

	limits := qbtapi.ShareLimits{
		RatioLimit:               qbtapi.Float64(2),
		SeedingTimeLimit:         qbtapi.Duration(48 * time.Hour),
		InactiveSeedingTimeLimit: qbtapi.Duration(qbtapi.NoSeedingTimeLimit),
		ShareLimitAction:         qbtapi.ShareLimitActionStop.Ptr(), // qBittorrent >= 5.2
	}
	if err := client.SetTorrentShareLimits(ctx, []string{hash}, limits); err != nil {
		panic(err)
	}
}

// README: "Adding torrents".
func Example_addingTorrents() {
	ctx, client := exampleClient()

	magnet, err := qbtapi.MagnetURIFromInfoHash("dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c")
	if err != nil {
		panic(err)
	}
	_, err = client.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &qbtapi.AddNewTorrentsOptions{Stopped: qbtapi.Bool(true)})
	switch {
	case errors.Is(err, qbtapi.ErrTorrentsNotAdded):
		fmt.Println("already there")
	case err != nil:
		panic(err)
	}
	hashes, err := qbtapi.MagnetURIInfoHashes(magnet)
	if err != nil {
		panic(err)
	}
	torrents, err := client.GetTorrentList(ctx, &qbtapi.TorrentListFilters{
		Hashes: []string{hashes.TorrentID()},
		Sort:   qbtapi.TorrentSortKeyAddedOn.Ptr(),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(len(torrents), "torrent listed")
}

// README: "Incremental sync".
func Example_incrementalSync() {
	ctx, client := exampleClient()

	var state qbtapi.MainData
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done(): // the program stops polling
			return
		case <-ticker.C:
		}
		// a full update replaces the map of the torrents: the ones it no longer has stay in this one
		previous := state.Torrents
		pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second) // a frozen server fails the poll
		delta, err := client.SyncMainData(pollCtx, &state)
		cancel()
		if err != nil {
			// the merged items are kept, the next poll gets a full update (the server may have sent an answer the
			// client did not get)
			fmt.Println("poll failed:", err)
			continue
		}
		for hash := range delta.Torrents { // the new and changed torrents (every torrent in a full update)
			torrent := state.Torrents[hash] // complete, merged TorrentInfo
			fmt.Printf("%s: %s %.1f%% %v\n", torrent.Name, torrent.State, torrent.Progress*100, torrent.DownloadSpeed)
		}
		removed := delta.TorrentsRemoved
		if delta.FullUpdate { // no removal list: the torrents it no longer has are gone
			for hash := range previous {
				if _, found := state.Torrents[hash]; !found {
					removed = append(removed, hash)
				}
			}
		}
		for _, hash := range removed {
			fmt.Println("removed:", hash)
		}
	}
}

// README: "Client options".
func Example_clientOptions() {
	endpoint, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		panic(err)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second // a frozen server fails the call (a streamed download is not cut)
	transport.IdleConnTimeout = 5 * time.Second        // the server closes the connections idle for 7 seconds
	customHTTP := &http.Client{Transport: transport}
	client, err := qbtapi.New(endpoint, qbtapi.PasswordAuth("admin", "password"),
		qbtapi.WithHTTPClient(customHTTP),
		qbtapi.WithUserAgent("my-app/1.0"),
	)
	if err != nil {
		panic(err)
	}
	fmt.Println(client)
}

// README: "Error handling".
func Example_errorHandling() {
	ctx, client := exampleClient()
	hash := "8c212779b4abde7c6bc608063a0d008b7e40ce32"

	if err := client.RenameTorrent(ctx, hash, ""); err != nil {
		var httpErr qbtapi.HTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusConflict {
			fmt.Println("rename refused:", httpErr.Message)
		}
	}
	switch err := client.Login(ctx); {
	case errors.Is(err, qbtapi.ErrCredentialsRejected):
		fmt.Println("the server no longer accepts these credentials")
	case errors.Is(err, qbtapi.ErrNoLoginSession):
		fmt.Println("this authentication mode has no login session")
	}
}
