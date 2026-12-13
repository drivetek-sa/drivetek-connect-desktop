package drop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// WaitHold is how long a Wait request is held open when nothing changes. The
// server holds at most 55 s; 25 s stays well inside common proxy timeouts.
const WaitHold = 25 * time.Second

// ErrNoWait means the server has no /.wait/ (a Drop server without
// drop-wait): poll the inbox instead.
var ErrNoWait = errors.New("the drop server has no /.wait/")

// WaitResult is the server's answer to Wait.
type WaitResult struct {
	// State identifies the inbox's contents; pass it to the next Wait.
	State string `json:"state"`
	// TimeMs is the server's time when it answered.
	TimeMs int64 `json:"time"`
	// Ready names the inbox's complete files: none is still being uploaded.
	Ready []string `json:"ready"`
}

// Wait asks the server to answer the moment inbox differs from state: at
// once when state is "" or out of date, otherwise when a file finishes
// uploading or is removed, or after hold. A missing inbox is a 404
// StatusError; a server without the endpoint is ErrNoWait.
func (c *Client) Wait(ctx context.Context, inbox, state string, hold time.Duration) (*WaitResult, error) {
	q := url.Values{}
	if state != "" {
		q.Set("state", state)
	}
	q.Set("hold", strconv.Itoa(int(hold/time.Second)))
	u := c.Base + "/.wait/" + url.PathEscape(inbox) + "?" + q.Encode()
	ctx, cancel := context.WithTimeout(ctx, hold+requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	c.noteDate(resp)
	// drop-wait marks every answer; anything else (dufs's 404, a proxy's
	// page) comes from a server without it.
	if resp.Header.Get("X-Drop-Wait") == "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, ErrNoWait
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, &StatusError{Method: http.MethodGet, URL: u, Code: resp.StatusCode}
	}
	var r WaitResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return nil, fmt.Errorf("waiting on %s: %w", inbox, err)
	}
	return &r, nil
}
