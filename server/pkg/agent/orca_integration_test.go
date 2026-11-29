//go:build agentintegration

package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func queryOrcaRepoPaths(t *testing.T, execPath string, cfg Config) []string {
	t.Helper()
	cmd := cfg.commandAt(execPath).exec(context.Background(), "repo", "list", "--json")
	bytes, err := outputOwned(cmd, cfg.Logger)
	if err != nil {
		t.Fatalf("failed to query orca repo list: %v", err)
	}
	var listOut orcaRepoListOutput
	if err := json.Unmarshal(bytes, &listOut); err != nil {
		t.Fatalf("failed to parse orca repo list: %v", err)
	}
	var paths []string
	for _, r := range listOut.Result.Repos {
		paths = append(paths, filepath.Clean(r.Path))
	}
	return paths
}

func TestOrcaResolveWorktreeSelectorIntegration(t *testing.T) {
	requireRealAgentSmoke(t)

	cfg := Config{}
	execPath, err := resolveOrcaExecutablePath(cfg)
	if err != nil {
		t.Skipf("skipping integration test: orca executable not found: %v", err)
	}

	baselineRepos := queryOrcaRepoPaths(t, execPath, cfg)

	tmpDir := t.TempDir()
	cleanTmp := filepath.Clean(tmpDir)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. Initially unregistered temp directory should be auto-registered and resolved
	selector, cleanup, err := resolveOrcaWorktreeSelector(ctx, execPath, cleanTmp, cfg)
	if err != nil {
		t.Fatalf("resolveOrcaWorktreeSelector failed on temp dir: %v", err)
	}
	if selector == "" {
		t.Fatalf("expected non-empty selector for %s", cleanTmp)
	}
	if cleanup == nil {
		t.Fatalf("expected non-nil cleanup function for auto-registered temp dir %s", cleanTmp)
	}

	// 2. Concurrent Run B acquires lease on the same directory
	selectorB, cleanupB, err := resolveOrcaWorktreeSelector(ctx, execPath, cleanTmp, cfg)
	if err != nil {
		t.Fatalf("second resolveOrcaWorktreeSelector call failed: %v", err)
	}
	if selectorB != selector {
		t.Errorf("expected Run B selector %q to match Run A %q", selector, selectorB)
	}
	if cleanupB == nil {
		t.Fatalf("expected non-nil cleanup for concurrent Run B lease holder")
	}

	// Verify repo is currently registered in Orca
	duringLease := queryOrcaRepoPaths(t, execPath, cfg)
	if len(duringLease) != len(baselineRepos)+1 {
		t.Fatalf("expected repo count %d during lease, got %d", len(baselineRepos)+1, len(duringLease))
	}

	// 3. Run A releases its lease: setup must NOT be deleted yet because Run B still holds it
	cleanup()
	afterReleaseA := queryOrcaRepoPaths(t, execPath, cfg)
	if len(afterReleaseA) != len(baselineRepos)+1 {
		t.Errorf("setup was deleted prematurely when Run A released while Run B still holds lease: %v", afterReleaseA)
	}

	// 4. Run B releases its lease: setup must now be deleted and baseline restored
	cleanupB()
	afterReleaseB := queryOrcaRepoPaths(t, execPath, cfg)
	if len(afterReleaseB) != len(baselineRepos) {
		t.Errorf("expected baseline repo count %d after Run B released, got %d (%v)",
			len(baselineRepos), len(afterReleaseB), afterReleaseB)
	}
	for _, p := range afterReleaseB {
		if p == cleanTmp {
			t.Errorf("temp dir %s still found in orca repos after all leases released", cleanTmp)
		}
	}

	// 5. Negative case: non-existent inaccessible path returns error and nil cleanup
	_, negCleanup, err := resolveOrcaWorktreeSelector(ctx, execPath, "/nonexistent/inaccessible/path/that/cannot/exist", cfg)
	if err == nil {
		t.Errorf("expected error for nonexistent path, got nil")
	}
	if negCleanup != nil {
		t.Errorf("expected nil cleanup on error, got non-nil")
	}
}

func TestOrcaExecuteAutoCleanupIntegration(t *testing.T) {
	requireRealAgentSmoke(t)

	cfg := Config{}
	execPath, err := resolveOrcaExecutablePath(cfg)
	if err != nil {
		t.Skipf("skipping integration test: orca executable not found: %v", err)
	}

	baselineRepos := queryOrcaRepoPaths(t, execPath, cfg)

	tmpDir := t.TempDir()
	cleanTmp := filepath.Clean(tmpDir)

	backend := &orcaBackend{cfg: cfg}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	sess, err := backend.Execute(ctx, "echo orca e2e complete", ExecOptions{
		Cwd: cleanTmp,
	})
	if err != nil {
		t.Fatalf("backend.Execute failed: %v", err)
	}

	res := <-sess.Result
	if res.Status != "completed" {
		t.Fatalf("expected completed status, got %s (err: %s)", res.Status, res.Error)
	}

	// Immediately after Execute yields final Result, the auto-registered repo must be cleaned up!
	afterRepos := queryOrcaRepoPaths(t, execPath, cfg)
	if len(afterRepos) != len(baselineRepos) {
		t.Errorf("repo list baseline mismatch after Execute: expected %d repos, got %d (%v vs %v)",
			len(baselineRepos), len(afterRepos), baselineRepos, afterRepos)
	}
	for _, p := range afterRepos {
		if p == cleanTmp {
			t.Errorf("temp dir %s still present in repo list after Execute finished", cleanTmp)
		}
	}
}
