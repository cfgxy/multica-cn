package daemon

import (
	"context"
	"path/filepath"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

type environmentReclaimClass struct {
	Rebuildable  bool
	Reason       string
	Repositories []string
}

func (d *Daemon) environmentArchiveDir() string {
	if d.cfg.EnvironmentArchiveDir != "" {
		return d.cfg.EnvironmentArchiveDir
	}
	return filepath.Join(d.cfg.WorkspacesRoot, environmentArchiveDirName)
}

func (d *Daemon) freeBytesForPath(path string) (*uint64, error) {
	if d.environmentFreeBytesFn != nil {
		return d.environmentFreeBytesFn(path)
	}
	return environmentFreeBytes(path)
}

func (d *Daemon) pathsSameFilesystem(pathA, pathB string) (bool, error) {
	if d.environmentSameFSFn != nil {
		return d.environmentSameFSFn(pathA, pathB)
	}
	return sameFilesystem(pathA, pathB)
}

// classifyEnvironmentReclaimability separates environments that can be cleanly
// rebuilt from source/remotes from environments holding unpushed commits, dirty
// changes, retained local checkouts, deliverables, or indeterminate state.
// Any inspection failure ("unavailable") is conservatively treated as
// unrebuildable so potentially valuable state is never deleted unarchived.
func classifyEnvironmentReclaimability(ctx context.Context, path, workspacesRoot string) environmentReclaimClass {
	if execenv.ProtectLocalWorktree(path) {
		return environmentReclaimClass{Rebuildable: false, Reason: "retained"}
	}
	repositories, repoReason := inspectWorktreeRepositories(ctx, path, workspacesRoot)
	if repoReason != "" {
		return environmentReclaimClass{Rebuildable: false, Reason: repoReason, Repositories: repositories}
	}
	deliverableReason := worktreeDeliverablesReason(ctx, path, repositories)
	if deliverableReason != "" {
		return environmentReclaimClass{Rebuildable: false, Reason: deliverableReason, Repositories: repositories}
	}
	return environmentReclaimClass{Rebuildable: true, Repositories: repositories}
}

// directReclaimEnvironmentOperation reclaims only verified-rebuildable
// environments directly without writing a local archive copy first.
func (d *Daemon) directReclaimEnvironmentOperation(ctx context.Context, path string) worktreeArchiveResult {
	result := worktreeArchiveResult{}
	owner, release, reason := d.lockArchiveEnvironment(ctx, path)
	if reason != "" {
		result.Reason = reason
		return result
	}
	defer release()

	result.WorkspaceID, result.TaskID = owner.WorkspaceID, owner.TaskID
	result.EnvironmentID = d.managedEnvironmentID(path, owner.WorkspaceID, owner.TaskID)
	result.OriginalBytes = dirSize(path)
	result.FreeBytesBefore, _ = d.freeBytesForPath(d.cfg.WorkspacesRoot)
	result.FreeBytesAfter = result.FreeBytesBefore

	class := classifyEnvironmentReclaimability(ctx, path, d.cfg.WorkspacesRoot)
	if !class.Rebuildable {
		result.Reason = "unrebuildable:" + class.Reason
		return result
	}

	unlockRepositories, err := execenv.LockEnvironmentArchiveRepositories(ctx, path)
	if err != nil {
		result.Reason = "repository_busy"
		return result
	}
	defer unlockRepositories()

	status, err := d.environmentTaskGCStatus(ctx, path, owner, nil)
	if err != nil || !isAgentTaskTerminal(status.Status) {
		result.Reason = "active"
		return result
	}
	if !validScopedTaskStatus(ctx, owner, status) {
		result.Reason = "scope_changed"
		return result
	}
	if scope, ok := ctx.Value(environmentScopeContextKey{}).(environmentOperationScope); ok && scope.Automatic {
		meta, err := execenv.ReadGCMeta(path)
		if err != nil {
			result.Reason = "unavailable"
			return result
		}
		if eligible, reason := d.automaticArchiveEligible(ctx, path, meta); !eligible {
			result.Reason = reason
			return result
		}
	}

	// Re-verify rebuildability under all locks before any mutation.
	class = classifyEnvironmentReclaimability(ctx, path, d.cfg.WorkspacesRoot)
	if !class.Rebuildable {
		result.Reason = "unrebuildable:" + class.Reason
		return result
	}

	for _, repo := range class.Repositories {
		common, err := worktreeGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			result.Reason = "unavailable"
			return result
		}
		gitDir, err := worktreeGit(ctx, repo, "rev-parse", "--absolute-git-dir")
		if err != nil {
			result.Reason = "unavailable"
			return result
		}
		if common != gitDir {
			if _, err := worktreeGit(ctx, common, "worktree", "remove", repo); err != nil {
				result.Reason = "unavailable"
				return result
			}
		}
	}

	if _, removed, _ := d.cleanTaskDir(path); !removed {
		result.Reason = "unavailable"
		return result
	}

	result.Reclaimed = true
	result.ExpectedNetFreedBytes = result.OriginalBytes
	if freeAfter, err := d.freeBytesForPath(d.cfg.WorkspacesRoot); err == nil {
		result.FreeBytesAfter = freeAfter
		if result.FreeBytesBefore != nil && result.FreeBytesAfter != nil {
			result.NetFreedBytes = int64(*result.FreeBytesAfter) - int64(*result.FreeBytesBefore)
		}
	}
	d.logger.Info("rebuildable environment directly reclaimed",
		"task_id", owner.TaskID,
		"environment_id", result.EnvironmentID,
		"original_bytes", result.OriginalBytes,
		"expected_net_freed_bytes", result.ExpectedNetFreedBytes,
		"net_freed_bytes", result.NetFreedBytes,
	)
	return result
}
