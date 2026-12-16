package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestAutomaticRecycleSeparatesRebuildableAndUnrebuildableEnvironments(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	d := scopedEnvironmentTestDaemon(t)
	d.rootCtx = t.Context()
	t.Cleanup(d.stopEnvironmentOperations)
	d.cfg.GCEnabled = true
	d.cfg.EnvironmentRecycleEnabled = true
	d.cfg.EnvironmentArchiveEnabled = true
	d.cfg.EnvironmentRecycleDirectRebuildable = true
	d.cfg.EnvironmentArchiveTTL = 0

	// 1. Clean pushed linked worktree -> rebuildable -> directly reclaimed without creating an archive.
	repo := createWorktreeTestRepo(t)
	cleanRoot := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "clean1", &execenv.GCMeta{
		Kind: execenv.GCKindIssue, WorkspaceID: "ws1", RuntimeID: "runtime", TaskID: "clean1", CompletedAt: time.Now().Add(-time.Hour),
	})
	cleanCheckout := filepath.Join(cleanRoot, "workdir", "repo")
	worktreeTestGit(t, repo, "worktree", "add", "-b", "agent/clean", cleanCheckout)

	if !d.scheduleAutomaticEnvironmentRecycle(t.Context(), cleanRoot) {
		t.Fatal("rebuildable environment was not scheduled for direct reclaim")
	}
	d.environmentOperationWorkers.Wait()
	if _, err := os.Stat(cleanRoot); !os.IsNotExist(err) {
		t.Fatalf("rebuildable environment was not directly reclaimed: %v", err)
	}
	archives, err := d.listEnvironmentArchives(t.Context(), "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if len(archives) != 0 {
		t.Fatalf("rebuildable environment unexpectedly created an archive: %+v", archives)
	}
	ops, err := d.listEnvironmentOperations(environmentOperationScope{WorkspaceID: "ws1", RuntimeID: "runtime"})
	if err != nil || len(ops) != 1 || ops[0].Action != "direct_reclaim" || ops[0].Status != "completed" {
		t.Fatalf("unexpected direct_reclaim operation receipt: %+v %v", ops, err)
	}

	// 2. Unrebuildable environment (dirty worktree + output deliverable) -> MUST archive and verify before reclaiming.
	dirtyRoot := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "dirty1", &execenv.GCMeta{
		Kind: execenv.GCKindIssue, WorkspaceID: "ws1", RuntimeID: "runtime", TaskID: "dirty1", CompletedAt: time.Now().Add(-time.Hour),
	})
	dirtyCheckout := filepath.Join(dirtyRoot, "workdir", "repo")
	worktreeTestGit(t, repo, "worktree", "add", "-b", "agent/dirty", dirtyCheckout)
	writeLifecycleFile(t, filepath.Join(dirtyCheckout, "uncommitted.txt"), "important local edit")
	writeLifecycleFile(t, filepath.Join(dirtyRoot, "output", "artifact.txt"), "deliverable")

	if !d.scheduleAutomaticEnvironmentRecycle(t.Context(), dirtyRoot) {
		t.Fatal("unrebuildable environment was not scheduled for archival")
	}
	d.environmentOperationWorkers.Wait()
	if _, err := os.Stat(dirtyRoot); !os.IsNotExist(err) {
		t.Fatalf("unrebuildable environment was not reclaimed after archival: %v", err)
	}
	archives, err = d.listEnvironmentArchives(t.Context(), "ws1")
	if err != nil || len(archives) != 1 {
		t.Fatalf("expected 1 archive for unrebuildable environment, got %+v %v", archives, err)
	}
	restored := d.restoreEnvironmentOperation(t.Context(), archives[0].ArchiveID, "ws1")
	if !restored.Restored {
		t.Fatalf("failed to restore unrebuildable archive: %+v", restored)
	}
	if data, err := os.ReadFile(filepath.Join(dirtyCheckout, "uncommitted.txt")); err != nil || string(data) != "important local edit" {
		t.Fatalf("uncommitted work lost after archive/restore: %q %v", data, err)
	}
}

func TestDirectReclaimRefusesUnrebuildableAndIndeterminateEnvironments(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	d := scopedEnvironmentTestDaemon(t)
	repo := createWorktreeTestRepo(t)

	// Unpushed commit in standalone clone -> unrebuildable
	unpushedRoot := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "unpushedtask", &execenv.GCMeta{
		Kind: execenv.GCKindIssue, WorkspaceID: "ws1", RuntimeID: "runtime", TaskID: "unpushedtask", CompletedAt: time.Now().Add(-time.Hour),
	})
	unpushedRepo := filepath.Join(unpushedRoot, "workdir")
	worktreeTestGit(t, repo, "clone", "--no-hardlinks", repo, unpushedRepo)
	worktreeTestGit(t, unpushedRepo, "config", "user.name", "Test")
	worktreeTestGit(t, unpushedRepo, "config", "user.email", "test@example.com")
	worktreeTestGit(t, unpushedRepo, "commit", "--allow-empty", "-m", "unpushed work")

	res := d.directReclaimEnvironmentOperation(t.Context(), unpushedRoot)
	if res.Reclaimed || !strings.HasPrefix(res.Reason, "unrebuildable:") {
		t.Fatalf("direct reclaim deleted unpushed environment: %+v", res)
	}
	if _, err := os.Stat(unpushedRoot); err != nil {
		t.Fatalf("unpushed environment missing: %v", err)
	}

	// Indeterminate ("unavailable") git state -> conservatively treated as unrebuildable
	brokenRoot := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "brokentask", &execenv.GCMeta{
		Kind: execenv.GCKindIssue, WorkspaceID: "ws1", RuntimeID: "runtime", TaskID: "brokentask", CompletedAt: time.Now().Add(-time.Hour),
	})
	writeLifecycleFile(t, filepath.Join(brokenRoot, "workdir", ".git", "HEAD"), "corrupt")
	resBroken := d.directReclaimEnvironmentOperation(t.Context(), brokenRoot)
	if resBroken.Reclaimed || resBroken.Reason != "unrebuildable:unavailable" {
		t.Fatalf("direct reclaim did not conservatively reject indeterminate env: %+v", resBroken)
	}
	if _, err := os.Stat(brokenRoot); err != nil {
		t.Fatalf("indeterminate environment missing: %v", err)
	}
}

func TestIndependentArchiveDirEndToEndIncludingRemoteAndContinuationReuse(t *testing.T) {
	d := newGCTestDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(protocol.TaskGCStatus{Status: "completed", WorkspaceID: "ws-leader", RuntimeID: "rt-leader", AgentID: "agent-leader", LifecycleSupported: true})
	}))
	independentArchiveRoot := filepath.Join(t.TempDir(), "custom-archives")
	d.cfg.EnvironmentArchiveDir = independentArchiveRoot
	d.mu.Lock()
	d.workspaces = map[string]*workspaceState{"ws-leader": {runtimeIDs: []string{"rt-leader"}}}
	d.runtimeIndex = map[string]Runtime{"rt-leader": {ID: "rt-leader"}}
	d.mu.Unlock()

	root := createTaskDir(t, d.cfg.WorkspacesRoot, "ws-leader", "first", &execenv.GCMeta{WorkspaceID: "ws-leader", TaskID: "first", RuntimeID: "rt-leader"})
	workdir := filepath.Join(root, "workdir")
	writeLeaderTaskMarker(t, workdir, "agent-leader", "issue-leader")
	writeLeaderManagedEnvProvenance(t, workdir, "ws-leader", "issue-leader", "agent-leader")
	writeLifecycleFile(t, filepath.Join(workdir, "code.txt"), "kept in independent archive")

	preview := d.archiveEnvironmentOperation(t.Context(), root, "", "")
	if preview.Reason != "" {
		t.Fatalf("preview failed: %+v", preview)
	}
	archived := d.archiveEnvironmentOperation(t.Context(), root, preview.Revision, strings.Repeat("a", 64))
	if !archived.Reclaimed {
		t.Fatalf("archive to independent dir failed: %+v", archived)
	}
	if _, err := os.Lstat(filepath.Join(d.cfg.WorkspacesRoot, environmentArchiveDirName)); !os.IsNotExist(err) {
		t.Fatalf("default archive dir created despite EnvironmentArchiveDir override: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(independentArchiveRoot, archived.ArchiveID, "manifest.json")); err != nil {
		t.Fatalf("archive missing from independent dir: %v", err)
	}

	remoteVal, err := d.executeEnvironmentCommand(t.Context(), environmentOperationScope{WorkspaceID: "ws-leader", RuntimeID: "rt-leader"}, protocol.EnvironmentCommand{Action: "archives"})
	if err != nil {
		t.Fatalf("remote archives lookup failed: %v", err)
	}
	summaries, ok := remoteVal.([]worktreeArchiveSummary)
	if !ok || len(summaries) != 1 || summaries[0].ArchiveID != archived.ArchiveID {
		t.Fatalf("unexpected remote archive list: %+v", remoteVal)
	}

	// Continuation reuse must restore from EnvironmentArchiveDir.
	task := leaderReuseTestTask("second")
	task.PriorWorkDir = workdir
	claim, reused, _, reusedOK, err := d.lockReusablePriorEnvRoot(t.Context(), task, nil, "")
	if claim != nil {
		defer claim.Release()
	}
	if err != nil || !reusedOK {
		t.Fatalf("continuation reuse failed with independent archive dir: %v %v", reusedOK, err)
	}
	if data, err := os.ReadFile(filepath.Join(reused, "code.txt")); err != nil || string(data) != "kept in independent archive" {
		t.Fatalf("restored file content mismatch: %q %v", data, err)
	}
}

func TestLocalArchiveQuotaAndRetentionEnforceNoDataLossGuard(t *testing.T) {
	d := scopedEnvironmentTestDaemon(t)
	archiveRoot := filepath.Join(t.TempDir(), "archives")
	d.cfg.EnvironmentArchiveDir = archiveRoot

	// Create first unrebuildable archive.
	firstRoot := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "t1", &execenv.GCMeta{WorkspaceID: "ws1", TaskID: "t1", RuntimeID: "runtime"})
	writeLifecycleFile(t, filepath.Join(firstRoot, "output", "first.bin"), strings.Repeat("1", 4096))
	p1 := d.archiveEnvironmentOperation(t.Context(), firstRoot, "", "")
	r1 := d.archiveEnvironmentOperation(t.Context(), firstRoot, p1.Revision, strings.Repeat("a", 64))
	if !r1.Reclaimed {
		t.Fatalf("first archive failed: %+v", r1)
	}
	firstArchiveSize := dirSize(filepath.Join(archiveRoot, r1.ArchiveID))

	// Configure strict quota that cannot fit a second archive without eviction, and keep AllowExternalEviction=false.
	scope := environmentOperationScope{WorkspaceID: "ws1", RuntimeID: "runtime"}
	policy := d.defaultEnvironmentPolicy()
	policy.MaxArchiveBytes = firstArchiveSize + 1024
	policy.ArchiveRetentionHours = 1
	policy.AllowExternalEviction = false
	if err := d.saveEnvironmentPolicy(scope, policy); err != nil {
		t.Fatal(err)
	}

	secondRoot := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "t2", &execenv.GCMeta{WorkspaceID: "ws1", TaskID: "t2", RuntimeID: "runtime"})
	writeLifecycleFile(t, filepath.Join(secondRoot, "output", "second.bin"), strings.Repeat("2", 4096))
	p2 := d.archiveEnvironmentOperation(t.Context(), secondRoot, "", "")
	r2 := d.archiveEnvironmentOperation(t.Context(), secondRoot, p2.Revision, strings.Repeat("b", 64))
	if r2.Reclaimed || r2.Reason != "archive_quota_exceeded" {
		t.Fatalf("expected archive_quota_exceeded without eviction authorization, got %+v", r2)
	}
	// First archive and second source environment MUST both remain intact.
	if _, err := os.Stat(filepath.Join(archiveRoot, r1.ArchiveID)); err != nil {
		t.Fatalf("sole local archive was evicted without replica or authorization: %v", err)
	}
	if _, err := os.Stat(secondRoot); err != nil {
		t.Fatalf("second source environment lost on quota failure: %v", err)
	}

	// Provide a CORRUPTED replica -> still MUST NOT allow eviction.
	replicaDir := filepath.Join(t.TempDir(), "replicas")
	d.cfg.EnvironmentArchiveReplicaDir = replicaDir
	if err := copyDirForPolicyTest(t, filepath.Join(archiveRoot, r1.ArchiveID), filepath.Join(replicaDir, r1.ArchiveID)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(replicaDir, r1.ArchiveID, "environment.tar.gz"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	r2Corrupt := d.archiveEnvironmentOperation(t.Context(), secondRoot, p2.Revision, strings.Repeat("b", 64))
	if r2Corrupt.Reclaimed || r2Corrupt.Reason != "archive_quota_exceeded" {
		t.Fatalf("corrupted replica authorized local archive eviction: %+v", r2Corrupt)
	}
	if _, err := os.Stat(filepath.Join(archiveRoot, r1.ArchiveID)); err != nil {
		t.Fatalf("local archive evicted based on corrupt replica: %v", err)
	}

	// Replace with a VERIFIED replica -> eviction is now authorized and second archive succeeds.
	if err := os.RemoveAll(filepath.Join(replicaDir, r1.ArchiveID)); err != nil {
		t.Fatal(err)
	}
	if err := copyDirForPolicyTest(t, filepath.Join(archiveRoot, r1.ArchiveID), filepath.Join(replicaDir, r1.ArchiveID)); err != nil {
		t.Fatal(err)
	}
	// Raise quota just above second estimated size (firstArchiveSize + EstimatedRequiredBytes > MaxArchiveBytes >= EstimatedRequiredBytes).
	policy.MaxArchiveBytes = r2.EstimatedRequiredBytes + 100
	if err := d.saveEnvironmentPolicy(scope, policy); err != nil {
		t.Fatal(err)
	}
	r2Verified := d.archiveEnvironmentOperation(t.Context(), secondRoot, p2.Revision, strings.Repeat("b", 64))
	if !r2Verified.Reclaimed {
		t.Fatalf("expected second archive to succeed after verified replica eviction: %+v", r2Verified)
	}
	if _, err := os.Stat(filepath.Join(archiveRoot, r1.ArchiveID)); !os.IsNotExist(err) {
		t.Fatalf("old archive was not evicted despite verified replica: %v", err)
	}
}

func TestLowDiskWatermarkPeakPreflightAndSameFSNetFreeGuard(t *testing.T) {
	d := scopedEnvironmentTestDaemon(t)
	d.cfg.EnvironmentMinimumFreeBytes = 100 << 20 // 100 MiB
	d.cfg.EnvironmentRequireNetFree = true

	root := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "tasknet", &execenv.GCMeta{WorkspaceID: "ws1", TaskID: "tasknet", RuntimeID: "runtime"})
	writeLifecycleFile(t, filepath.Join(root, "output", "small.txt"), "small")
	preview := d.archiveEnvironmentOperation(t.Context(), root, "", "")

	// 1. Free space <= low-water mark -> abort with low_disk_watermark, source intact.
	lowFree := uint64(50 << 20)
	d.environmentFreeBytesFn = func(string) (*uint64, error) { return &lowFree, nil }
	resLow := d.archiveEnvironmentOperation(t.Context(), root, preview.Revision, strings.Repeat("1", 64))
	if resLow.Reclaimed || resLow.Reason != "low_disk_watermark" || resLow.EstimatedRequiredBytes <= 0 || resLow.FreeBytesBefore == nil || *resLow.FreeBytesBefore != lowFree {
		t.Fatalf("unexpected low_disk_watermark result: %+v", resLow)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("source lost on low watermark: %v", err)
	}

	// 2. Free space above watermark but below watermark + estimated_required_bytes -> insufficient_archive_space.
	tightFree := uint64(110 << 20)
	d.environmentFreeBytesFn = func(string) (*uint64, error) { return &tightFree, nil }
	resTight := d.archiveEnvironmentOperation(t.Context(), root, preview.Revision, strings.Repeat("2", 64))
	if resTight.Reclaimed || resTight.Reason != "insufficient_archive_space" || resTight.EstimatedRequiredBytes <= 0 {
		t.Fatalf("unexpected insufficient_archive_space result: %+v", resTight)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("source lost on insufficient peak space: %v", err)
	}

	// 3. Rebuildable environment CAN still be directly reclaimed even when disk is below low-water mark.
	rebuildableRoot := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "rebld1", &execenv.GCMeta{WorkspaceID: "ws1", TaskID: "rebld1", RuntimeID: "runtime"})
	d.environmentFreeBytesFn = func(string) (*uint64, error) { return &lowFree, nil }
	resDirect := d.directReclaimEnvironmentOperation(t.Context(), rebuildableRoot)
	if !resDirect.Reclaimed {
		t.Fatalf("direct reclaim failed under low watermark: %+v", resDirect)
	}

	// 4. Same-FS zero-net-free check: plenty of free space, small incompressible dir where archive >= original ->
	// must abort before deleting source, roll back archive, and return no_net_space_freed.
	plentyFree := uint64(10 << 30)
	d.environmentFreeBytesFn = func(string) (*uint64, error) { return &plentyFree, nil }
	d.environmentSameFSFn = func(string, string) (bool, error) { return true, nil }
	resNoNet := d.archiveEnvironmentOperation(t.Context(), root, preview.Revision, strings.Repeat("3", 64))
	if resNoNet.Reclaimed || resNoNet.Reason != "no_net_space_freed" || resNoNet.ArchiveDiskBytes < resNoNet.OriginalBytes {
		t.Fatalf("expected no_net_space_freed rollback, got %+v", resNoNet)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("source deleted despite zero net space freed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(d.environmentArchiveDir(), resNoNet.ArchiveID)); !os.IsNotExist(err) {
		t.Fatalf("new zero-net-free archive was not rolled back: %v", err)
	}

	// 5. Cross-FS independent archive dir: even when archive >= original on small dir, succeeds because workspace volume frees OriginalBytes.
	d.cfg.EnvironmentArchiveDir = filepath.Join(t.TempDir(), "separate-volume-archives")
	d.environmentSameFSFn = func(string, string) (bool, error) { return false, nil }
	afterFree := plentyFree + uint64(preview.OriginalBytes)
	calls := 0
	d.environmentFreeBytesFn = func(path string) (*uint64, error) {
		calls++
		if calls >= 3 && path == d.cfg.WorkspacesRoot {
			return &afterFree, nil
		}
		return &plentyFree, nil
	}
	resCross := d.archiveEnvironmentOperation(t.Context(), root, preview.Revision, strings.Repeat("4", 64))
	if !resCross.Reclaimed || resCross.SameFilesystem || resCross.ExpectedNetFreedBytes != resCross.OriginalBytes || resCross.NetFreedBytes <= 0 {
		t.Fatalf("cross-filesystem archive reclaim failed: %+v", resCross)
	}
}

func TestLoadConfigEnvironmentArchiveControls(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("MULTICA_WORKSPACES_ROOT", ws)
	t.Setenv("MULTICA_DAEMON_AUTO_UPDATE", "false")

	cfg, err := LoadConfig(Overrides{})
	if err != nil {
		t.Fatalf("default LoadConfig failed: %v", err)
	}
	if !cfg.EnvironmentRecycleDirectRebuildable || cfg.EnvironmentArchiveAllowEviction || !cfg.EnvironmentRequireNetFree {
		t.Fatalf("unexpected default archive policy config: %+v", cfg)
	}
	if cfg.EnvironmentArchiveDir != filepath.Join(ws, environmentArchiveDirName) {
		t.Fatalf("unexpected default archive dir: %s", cfg.EnvironmentArchiveDir)
	}

	// Negative TTL rejected
	t.Setenv("MULTICA_ENVIRONMENT_ARCHIVE_TTL", "-1h")
	if _, err := LoadConfig(Overrides{}); err == nil {
		t.Fatal("negative MULTICA_ENVIRONMENT_ARCHIVE_TTL accepted")
	}
	t.Setenv("MULTICA_ENVIRONMENT_ARCHIVE_TTL", "24h")

	// Relative archive dir rejected
	t.Setenv("MULTICA_ENVIRONMENT_ARCHIVE_DIR", "relative/archive")
	if _, err := LoadConfig(Overrides{}); err == nil {
		t.Fatal("relative MULTICA_ENVIRONMENT_ARCHIVE_DIR accepted")
	}

	// Symlink archive dir rejected
	realArchive := t.TempDir()
	linkArchive := filepath.Join(t.TempDir(), "link-archive")
	if err := os.Symlink(realArchive, linkArchive); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_ENVIRONMENT_ARCHIVE_DIR", linkArchive)
	if _, err := LoadConfig(Overrides{}); err == nil {
		t.Fatal("symlink MULTICA_ENVIRONMENT_ARCHIVE_DIR accepted")
	}
	t.Setenv("MULTICA_ENVIRONMENT_ARCHIVE_DIR", realArchive)

	// Symlink replica dir rejected
	t.Setenv("MULTICA_ENVIRONMENT_ARCHIVE_REPLICA_DIR", linkArchive)
	if _, err := LoadConfig(Overrides{}); err == nil {
		t.Fatal("symlink MULTICA_ENVIRONMENT_ARCHIVE_REPLICA_DIR accepted")
	}
}

func copyDirForPolicyTest(t *testing.T, src, dst string) error {
	t.Helper()
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}
