package qbtapi

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func TestClientDataDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	const key1, key2 = "qbtapi_test_key1", "qbtapi_test_key2"

	before, err := c.LoadClientData(ctx, nil)
	if !serverVersionAtLeast(t, c, ctx, 5, 2) {
		if !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("LoadClientData before 5.2: expected a 404 HTTPError, got %v", err)
		}
		if err = c.StoreClientData(ctx, map[string]any{key1: 1}); !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("StoreClientData before 5.2: expected a 404 HTTPError, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("LoadClientData (all): %v", err)
	}
	defer func() {
		_ = c.StoreClientData(ctx, map[string]any{key1: nil, key2: nil})
		if after, err := c.LoadClientData(ctx, nil); err != nil || !reflect.DeepEqual(after, before) {
			t.Errorf("client data not restored: %v (%v), was %v", after, err, before)
		}
	}()

	// store two keys, read them back (all keys, and a selection)
	value1 := map[string]any{"nested": []any{"a", float64(2), true}}
	if err = c.StoreClientData(ctx, map[string]any{key1: value1, key2: "text"}); err != nil {
		t.Fatalf("StoreClientData: %v", err)
	}
	all, err := c.LoadClientData(ctx, nil)
	if err != nil {
		t.Fatalf("LoadClientData (all, after store): %v", err)
	}
	if !reflect.DeepEqual(all[key1], value1) || all[key2] != "text" || len(all) != len(before)+2 {
		t.Fatalf("client data after store: %v", all)
	}
	selected, err := c.LoadClientData(ctx, []string{key2, "qbtapi_absent_key"})
	if err != nil {
		t.Fatalf("LoadClientData (selection): %v", err)
	}
	if !reflect.DeepEqual(selected, map[string]any{key2: "text"}) {
		t.Fatalf("selected client data: %v", selected)
	}

	// a nil value removes the key, the others are kept
	if err = c.StoreClientData(ctx, map[string]any{key2: nil}); err != nil {
		t.Fatalf("StoreClientData (remove): %v", err)
	}
	if selected, err = c.LoadClientData(ctx, []string{key1, key2}); err != nil || !reflect.DeepEqual(selected, map[string]any{key1: value1}) {
		t.Fatalf("client data after removing a key: %v (%v)", selected, err)
	}
	if err = c.StoreClientData(ctx, nil); err == nil {
		t.Error("StoreClientData accepted empty data")
	}
}
