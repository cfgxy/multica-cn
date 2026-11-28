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

	// Ensure cleanup is executed and baseline is restored when test completes
	t.Cleanup(func() {
		cleanup()
		afterCleanup := queryOrcaRepoPaths(t, execPath, cfg)
		if len(afterCleanup) != len(baselineRepos) {
			t.Errorf("baseline repo count mismatch after cleanup: expected %d, got %d (%v vs %v)",
				len(baselineRepos), len(afterCleanup), baselineRepos, afterCleanup)
		}
		for _, p := range afterCleanup {
			if p == cleanTmp {
				t.Errorf("temp dir %s still found in orca repos after cleanup", cleanTmp)
			}
		}
	})

	// 2. Subsequent call should hit cache and return nil cleanup
	cachedSelector, secondCleanup, err := resolveOrcaWorktreeSelector(ctx, execPath, cleanTmp, cfg)
	if err != nil {
		t.Fatalf("second resolveOrcaWorktreeSelector call failed: %v", err)
	}
	if cachedSelector != selector {
		t.Errorf("expected cached selector %q, got %q", selector, cachedSelector)
	}
	if secondCleanup != nil {
		t.Errorf("expected nil cleanup on cached selector lookup, got non-nil")
	}

	// 3. Negative case: non-existent inaccessible path returns error and nil cleanup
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
