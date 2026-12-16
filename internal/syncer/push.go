package syncer

import (
	"log/slog"

	"github.com/northhalf/git-auto-sync/internal/config"
)

// @description    Pushes to the configured upstream.
//
// push runs git push with an explicit HEAD:refs/heads/<upstream> refspec so a local branch whose
// name differs from its configured upstream branch pushes cleanly. It skips repositories without a
// configured upstream or tracking a local branch (remote "."). It never logs the remote URL.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to push"
//
// @return          error       "nil on success or no upstream, or a branch lookup or Git error"
func push(logger *slog.Logger, repoConfig config.RepoConfig) error {
	logger.Debug("starting push")

	bi, err := readBranchInfo(repoConfig.RepoPath)
	if err != nil {
		logger.Error("push failed", "operation", "read branch information", "error", err)
		return err
	}

	if !bi.hasUpstream() {
		logger.Info("push skipped", "reason", "no upstream")
		return nil
	}

	if bi.UpstreamRemote == "." {
		logger.Info("push skipped", "reason", "local upstream", "branch", bi.UpstreamBranch)
		return nil
	}

	if _, err := gitCommand(logger, repoConfig, []string{"push", bi.UpstreamRemote, "HEAD:refs/heads/" + bi.UpstreamBranch}); err != nil {
		logger.Error("push failed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch, "error", err)
		return err
	}

	logger.Info("push completed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch)
	return nil
}
