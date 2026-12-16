//go:build !windows

package ipc

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"
)

// @description    Returns the platform default local IPC endpoint address.
//
// DefaultAddress places daemon.sock beside config.json under the user's configuration directory.
//
// @return          string  "Unix domain socket path for the daemon"
//
// @return          error   "nil on success, or an error resolving the config directory"
func DefaultAddress() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, "git-auto-sync", "daemon.sock"), nil
}

// @description    Creates a Unix domain socket listener with owner-only permissions.
//
// listen ensures the socket's parent directory exists, checks any existing socket file so a stale
// socket from an ungraceful exit is removed without disturbing an active listener, binds the Unix
// socket, and restricts permissions to 0600.
//
// @param           addr          "Unix domain socket file path"
//
// @return          net.Listener  "socket listener"
//
// @return          error         "nil on success, or a directory, dial, listen, or chmod error"
func listen(addr string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(addr), 0o700); err != nil {
		return nil, err
	}

	if _, err := os.Stat(addr); err == nil {
		probeCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		conn, dialErr := dial(probeCtx, addr)
		cancel()
		if dialErr == nil {
			_ = conn.Close()
			return nil, errors.New("daemon IPC socket is already active")
		}
		_ = os.Remove(addr)
	}

	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(addr, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// @description    Connects to a Unix domain socket at addr.
//
// @param           ctx       "context governing the dial timeout or cancellation"
//
// @param           addr      "Unix domain socket path"
//
// @return          net.Conn  "connected socket"
//
// @return          error     "nil on success, or a dial error"
func dial(ctx context.Context, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", addr)
}
