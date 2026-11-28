//go:build agentintegration

package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestOrcaResolveWorktreeSelectorIntegration(t *testing.T) {
	requireRealAgentSmoke(t)

	cfg := Config{}
	execPath, err := resolveOrcaExecutablePath(cfg)
	if err != nil {
		t.Skipf("skipping integration test: orca executable not found: %v", err)
	}

	tmpDir := t.TempDir()
	cleanTmp := filepath.Clean(tmpDir)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Initially unregistered temp directory should be auto-registered and resolved
	selector, err := resolveOrcaWorktreeSelector(ctx, execPath, cleanTmp, cfg)
	if err != nil {
		t.Fatalf("resolveOrcaWorktreeSelector failed on temp dir: %v", err)
	}
	if selector == "" {
		t.Fatalf("expected non-empty selector for %s", cleanTmp)
	}

	// 2. Subsequent call should hit cache or show
	cachedSelector, err := resolveOrcaWorktreeSelector(ctx, execPath, cleanTmp, cfg)
	if err != nil {
		t.Fatalf("second resolveOrcaWorktreeSelector call failed: %v", err)
	}
	if cachedSelector != selector {
		t.Errorf("expected cached selector %q, got %q", selector, cachedSelector)
	}

	// 3. Negative case: non-existent inaccessible path returns error
	_, err = resolveOrcaWorktreeSelector(ctx, execPath, "/nonexistent/inaccessible/path/that/cannot/exist", cfg)
	if err == nil {
		t.Errorf("expected error for nonexistent path, got nil")
	}
}
