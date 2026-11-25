package qbtapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

/*
	Client data (not documented in the wiki)
	https://github.com/qbittorrent/qBittorrent/pull/23088
*/

const (
	clientDataAPIName = "clientdata"
)

// LoadClientData returns the client data stored on the server (a JSON object shared by the WebUI clients,
// e.g. WebUI settings): only the given keys (absent keys are not returned), or every key when keys is empty.
// Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/23088).
func (c *Client) LoadClientData(ctx context.Context, keys []string) (data map[string]any, err error) {
	var parameters map[string]string
	if len(keys) > 0 {
		var encodedKeys []byte
		if encodedKeys, err = json.Marshal(keys); err != nil {
			err = fmt.Errorf("marshaling keys failed: %w", err)
			return
		}
		parameters = map[string]string{"keys": string(encodedKeys)}
	}
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
	req, err := c.requestBuild(ctx, "POST", clientDataAPIName, "load", parameters, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &data, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// StoreClientData stores client data on the server: each key of data is set to its value (any JSON
// encodable value), a nil value removes the key. The other stored keys are kept. The whole stored data must
// not exceed 1 MiB (409 HTTPError). Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/23088).
func (c *Client) StoreClientData(ctx context.Context, data map[string]any) (err error) {
	if len(data) == 0 {
		err = errors.New("data can't be empty")
		return
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		err = fmt.Errorf("marshaling data failed: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", clientDataAPIName, "store", map[string]string{
		"data": string(encoded),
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
