package syncer

import (
	"errors"
	"log/slog"
	"os/exec"
	"strings"

	"github.com/northhalf/git-auto-sync/internal/config"
)

var errNoGitAuthorEmail = errors.New("missing git author email")
var errNoGitAuthorName = errors.New("missing git author name")

// @description    Validates Git author identity.
//
// ensureGitAuthor verifies that Git user.email and user.name are set without logging either value,
// returning a specific missing-author error or the underlying Git command error. It queries Git
// directly via gitCommand so repository-scoped environment overrides (HOME, USERPROFILE,
// XDG_CONFIG_HOME, GIT_CONFIG_GLOBAL) are isolated to the subprocess instead of mutating
// process-global environment variables across concurrent watchers. Empty values are treated as
// missing.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to inspect"
//
// @return          error       "nil when both author values exist, or an author or Git error"
func ensureGitAuthor(logger *slog.Logger, repoConfig config.RepoConfig) error {
	logger.Debug("starting git author verification")

	email, err := readGitConfigValue(logger, repoConfig, "user.email")
	if err != nil {
		logger.Error("git author verification failed", "operation", "read config", "field", "user.email", "error", err)
		return err
	}
	if email == "" {
		logger.Error("git author verification failed", "field", "user.email", "error", errNoGitAuthorEmail)
		return errNoGitAuthorEmail
	}

	name, err := readGitConfigValue(logger, repoConfig, "user.name")
	if err != nil {
		logger.Error("git author verification failed", "operation", "read config", "field", "user.name", "error", err)
		return err
	}
	if name == "" {
		logger.Error("git author verification failed", "field", "user.name", "error", errNoGitAuthorName)
		return errNoGitAuthorName
	}

	logger.Info("git author verified")
	return nil
}

// @description    Reads one Git configuration value using repository-scoped environment overrides.
//
// readGitConfigValue executes `git config --get <key>` inside the repository subprocess
// environment. Git exits with status 1 when the key is unset, which is normalized to an empty
// string and nil error; all other non-zero exit statuses (such as unreadable repositories or invalid
// config syntax, exit 128) are returned as errors.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "repository, executable, and environment configuration"
//
// @param           key         "Git config key to look up"
//
// @return          string      "trimmed config value, or empty when unset"
//
// @return          error       "nil when read or unset, or an underlying Git error"
func readGitConfigValue(logger *slog.Logger, repoConfig config.RepoConfig, key string) (string, error) {
	out, err := gitCommand(logger, repoConfig, []string{"config", "--get", key})
	if err != nil {
		var exerr *exec.ExitError
		if errors.As(err, &exerr) && exerr.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// @description    Parses environment entries into a map.
//
// envMapFromSlice converts a slice of KEY=VALUE entries into a map. The last occurrence wins
// when a key appears multiple times. Entries without an '=' separator are stored with an empty
// value.
//
// @param           env     "environment entries in key=value form"
//
// @return          map[string]string  "parsed environment map"
func envMapFromSlice(env []string) map[string]string {
	m := make(map[string]string)
	for _, s := range env {
		k, v, _ := strings.Cut(s, "=")
		m[k] = v
	}
	return m
}
