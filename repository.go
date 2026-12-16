package main

import "github.com/northhalf/git-auto-sync/internal/config"

var errRepoPathInvalid = config.ErrRepoPathInvalid

// @description    Validates a Git worktree path.
//
// isValidGitRepo delegates repository validation and upward root resolution to
// config.ValidateGitRepo.
//
// @param           repoPath  "caller-provided path to validate as a Git repository or descendant"
//
// @return          string    "repository root derived from the caller-provided path"
//
// @return          error     "nil on success, or an error for an invalid path or repository"
func isValidGitRepo(repoPath string) (string, error) {
	return config.ValidateGitRepo(repoPath)
}
