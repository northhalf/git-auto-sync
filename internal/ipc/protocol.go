// Package ipc implements a lightweight local control channel between the headless daemon and
// desktop GUI/CLI clients over platform-native IPC (Windows Named Pipes or Unix Domain Sockets).
package ipc

import (
	"errors"
	"time"
)

// ErrDaemonUnavailable indicates that the daemon IPC endpoint is not listening or unreachable.
var ErrDaemonUnavailable = errors.New("daemon IPC unavailable")

// HealthResponse reports daemon IPC liveness and process metadata.
type HealthResponse struct {
	OK        bool      `json:"ok"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"startedAt"`
}

// RepoRequest names a tracked repository for an on-demand daemon control action.
type RepoRequest struct {
	Repo string `json:"repo"`
}

// ActionResponse reports the result of a daemon control request.
type ActionResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

// Handler defines the daemon actions exposed over local IPC.
type Handler interface {
	TriggerSync(repo string) error
	ResumeRepo(repo string) error
	Reload()
}
