package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// Client calls the daemon's local IPC endpoints over a Unix socket or Windows Named Pipe.
type Client struct {
	http *http.Client
}

// @description    Creates a local IPC client targeting addr.
//
// @param           addr     "platform IPC address (Named Pipe or Unix socket path)"
//
// @return          *Client  "configured client with a 5-second request timeout"
func NewClient(addr string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := dial(ctx, addr)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrDaemonUnavailable, err)
			}
			return conn, nil
		},
	}
	return &Client{
		http: &http.Client{
			Transport: &http.Transport{
				DisableKeepAlives: true,
				DialContext:       transport.DialContext,
			},
			Timeout: 5 * time.Second,
		},
	}
}

// @description    Queries the daemon's health endpoint.
//
// @param           ctx             "context for the request"
//
// @return          HealthResponse  "daemon liveness and PID metadata"
//
// @return          error           "nil on success, ErrDaemonUnavailable if unreachable, or HTTP/JSON error"
func (c *Client) Health(ctx context.Context) (HealthResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://daemon/v1/health", nil)
	if err != nil {
		return HealthResponse{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return HealthResponse{}, wrapClientErr(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return HealthResponse{}, fmt.Errorf("health request failed with status %d", resp.StatusCode)
	}
	var out HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return HealthResponse{}, err
	}
	return out, nil
}

// @description    Requests an immediate sync for repo.
//
// @param           ctx    "context for the request"
//
// @param           repo   "repository root path"
//
// @return          error  "nil on success, ErrDaemonUnavailable if unreachable, or server error"
func (c *Client) SyncRepo(ctx context.Context, repo string) error {
	return c.postAction(ctx, "/v1/repos/sync", RepoRequest{Repo: repo})
}

// @description    Requests resuming a paused watcher for repo.
//
// @param           ctx    "context for the request"
//
// @param           repo   "repository root path"
//
// @return          error  "nil on success, ErrDaemonUnavailable if unreachable, or server error"
func (c *Client) ResumeRepo(ctx context.Context, repo string) error {
	return c.postAction(ctx, "/v1/repos/resume", RepoRequest{Repo: repo})
}

// @description    Notifies the daemon to reload configuration immediately.
//
// @param           ctx    "context for the request"
//
// @return          error  "nil on success, ErrDaemonUnavailable if unreachable, or server error"
func (c *Client) Reload(ctx context.Context) error {
	return c.postAction(ctx, "/v1/reload", nil)
}

func (c *Client) postAction(ctx context.Context, path string, payload any) error {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return wrapClientErr(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var actionResp ActionResponse
	if decErr := json.NewDecoder(resp.Body).Decode(&actionResp); decErr == nil && actionResp.Message != "" {
		return errors.New(actionResp.Message)
	}
	return fmt.Errorf("request %s failed with status %d", path, resp.StatusCode)
}

func wrapClientErr(err error) error {
	if errors.Is(err, ErrDaemonUnavailable) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrDaemonUnavailable, err)
}
