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

	// Stop session to release dynamic lease and tear down worker
	if err := backend.StopSession(ctx, res.SessionID); err != nil {
		t.Fatalf("StopSession failed: %v", err)
	}

	// Immediately after session is stopped, the auto-registered repo must be cleaned up!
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

func TestOrcaContinuousSessionIntegration(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// Round 1: Cold start with --keep-open on dynamically registered directory
	t.Logf("starting round 1 cold start on %s", cleanTmp)
	round1Start := time.Now()
	sess1, err := backend.Execute(ctx, "echo round 1: continuous session baseline", ExecOptions{
		Cwd: cleanTmp,
	})
	if err != nil {
		t.Fatalf("round 1 execute failed: %v", err)
	}
	res1 := <-sess1.Result
	round1Dur := time.Since(round1Start)
	if res1.Status != "completed" {
		t.Fatalf("round 1 expected completed, got %s (err: %s)", res1.Status, res1.Error)
	}
	if res1.SessionID == "" {
		t.Fatalf("round 1 expected non-empty SessionID")
	}
	t.Logf("round 1 finished in %v with SessionID: %s", round1Dur, res1.SessionID)

	// Verify repo is still registered during active session (kept open)
	activeRepos := queryOrcaRepoPaths(t, execPath, cfg)
	if len(activeRepos) != len(baselineRepos)+1 {
		t.Errorf("expected repo count %d during active continuous session, got %d", len(baselineRepos)+1, len(activeRepos))
	}

	// Round 2: Warm reuse via orchestration send to same worker dispatch
	t.Logf("starting round 2 warm reuse targeting dispatch %s", res1.SessionID)
	round2Start := time.Now()
	sess2, err := backend.Execute(ctx, "echo round 2: context retained verification", ExecOptions{
		Cwd:             cleanTmp,
		ResumeSessionID: res1.SessionID,
	})
	if err != nil {
		t.Fatalf("round 2 execute failed: %v", err)
	}
	res2 := <-sess2.Result
	round2Dur := time.Since(round2Start)
	if res2.Status != "completed" {
		t.Fatalf("round 2 expected completed, got %s (err: %s)", res2.Status, res2.Error)
	}
	if res2.SessionID == "" {
		t.Fatalf("round 2 expected non-empty SessionID")
	}
	t.Logf("round 2 finished in %v with SessionID: %s", round2Dur, res2.SessionID)

	// Round 3: Clean up session and verify resource zero-leak
	if err := backend.StopSession(ctx, res2.SessionID); err != nil {
		t.Fatalf("StopSession failed: %v", err)
	}

	afterRepos := queryOrcaRepoPaths(t, execPath, cfg)
	if len(afterRepos) != len(baselineRepos) {
		t.Errorf("repo list baseline mismatch after StopSession: expected %d repos, got %d (%v vs %v)",
			len(baselineRepos), len(afterRepos), baselineRepos, afterRepos)
	}
	for _, p := range afterRepos {
		if p == cleanTmp {
			t.Errorf("temp dir %s still present in repo list after StopSession", cleanTmp)
		}
	}

	// Round 4: Negative test - resuming the stopped session must report ResumeRejected
	sess4, err := backend.Execute(ctx, "echo round 4 should reject", ExecOptions{
		Cwd:             cleanTmp,
		ResumeSessionID: res2.SessionID,
	})
	if err != nil {
		t.Fatalf("round 4 execute call unexpected error: %v", err)
	}
	res4 := <-sess4.Result
	if res4.Status != "failed" || !res4.ResumeRejected {
		t.Errorf("expected round 4 to fail with ResumeRejected=true, got status=%s rejected=%v", res4.Status, res4.ResumeRejected)
	}
}
