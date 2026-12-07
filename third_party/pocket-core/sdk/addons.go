package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// App add-ons on demand: an optional part of the app's stack that Pocket Core declared for it
// (Pocket Photos' bundled Immich) and switches on or off when the app asks, with the app's own token.
// The work runs in the background on the server; poll AddonStatus until State is no longer
// "installing" or "removing".

// AddonState is where an add-on stands. State: installing | removing | ready | absent | failed.
type AddonState struct {
	Addon   string `json:"addon"`
	State   string `json:"state"`
	Message string `json:"message"`
}

// ErrAddonsUnsupported: this Core has no add-on routes (older than 0.64.0); switch the add-on by hand.
var ErrAddonsUnsupported = errors.New("pocket core: add-ons are not supported by this Core")

// ErrUnknownAddon: Core doesn't declare that add-on for this app.
var ErrUnknownAddon = errors.New("pocket core: no such add-on for this app")

// AddonStatus reads where the add-on stands.
func (c *Client) AddonStatus(ctx context.Context, name string) (*AddonState, error) {
	return c.addon(ctx, http.MethodGet, name, nil)
}

// RequestAddon asks Core to switch the add-on on (enable) or off. Core answers at once (State
// "installing" or "removing"); the switch goes on in the background.
func (c *Client) RequestAddon(ctx context.Context, name string, enable bool) (*AddonState, error) {
	return c.addon(ctx, http.MethodPost, name, map[string]bool{"enable": enable})
}

// addon calls the route itself: a 404 must be told apart (no route vs. no such add-on), and a
// refusal still says where the add-on stands.
func (c *Client) addon(ctx context.Context, method, name string, body any) (*AddonState, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1/apps/self/addons/"+url.PathEscape(name), rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.opts.UserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var out struct {
		AddonState
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &out)
	switch {
	case res.StatusCode == http.StatusNotFound && out.Addon == "":
		return nil, ErrAddonsUnsupported
	case res.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%w: %s", ErrUnknownAddon, name)
	case res.StatusCode >= 300:
		msg := out.Error
		if msg == "" {
			msg = out.Message
		}
		if msg == "" {
			msg = res.Status
		}
		err := fmt.Errorf("core: HTTP %d: %s", res.StatusCode, msg)
		if out.State != "" {
			st := out.AddonState
			return &st, err
		}
		return nil, err
	}
	st := out.AddonState
	if st.Addon == "" {
		st.Addon = name
	}
	return &st, nil
}
