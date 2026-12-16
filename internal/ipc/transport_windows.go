//go:build windows

package ipc

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
)

const windowsPipeAddress = `\\.\pipe\git-auto-sync-daemon`

// @description    Returns the platform default local IPC endpoint address.
//
// @return          string  "Windows named pipe path for the daemon"
//
// @return          error   "always nil on Windows"
func DefaultAddress() (string, error) {
	return windowsPipeAddress, nil
}

// @description    Creates a Windows Named Pipe listener accessible to authenticated local users.
//
// listen configures a security descriptor granting LocalSystem and Built-in Administrators full
// control and Authenticated Users read/write access so a LocalSystem daemon service accepts
// requests from the desktop user's GUI or CLI process.
//
// @param           addr          "named pipe path"
//
// @return          net.Listener  "named pipe listener"
//
// @return          error         "nil on success, or a pipe creation error"
func listen(addr string) (net.Listener, error) {
	return winio.ListenPipe(addr, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;AU)",
		InputBufferSize:    65536,
		OutputBufferSize:   65536,
	})
}

// @description    Connects to the Windows Named Pipe at addr.
//
// @param           ctx       "context governing the dial timeout or cancellation"
//
// @param           addr      "named pipe path"
//
// @return          net.Conn  "connected pipe handle"
//
// @return          error     "nil on success, or a dial error"
func dial(ctx context.Context, addr string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, addr)
}
