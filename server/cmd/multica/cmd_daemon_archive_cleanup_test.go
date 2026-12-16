package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/spf13/cobra"
)

func newArchiveCleanupTestCmd(t *testing.T) (*cobra.Command, *bytes.Buffer) {
	t.Helper()
	cmd := &cobra.Command{}
	f := cmd.Flags()
	f.Bool("dry-run", false, "")
	f.String("workspaces-root", "", "")
	f.String("archive-root", "", "")
	f.String("output", "table", "")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	return cmd, &buf
}

func TestDaemonArchiveCleanupCommand(t *testing.T) {
	archiveRoot := t.TempDir()
	pending := filepath.Join(archiveRoot, ".pending-123", "verify", "tmp.txt")
	if err := os.MkdirAll(filepath.Dir(pending), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pending, []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}

	// Dry-run JSON output
	cmd, buf := newArchiveCleanupTestCmd(t)
	_ = cmd.Flags().Set("archive-root", archiveRoot)
	_ = cmd.Flags().Set("dry-run", "true")
	_ = cmd.Flags().Set("output", "json")
	if err := runDaemonArchiveCleanup(cmd, nil); err != nil {
		t.Fatalf("dry-run json failed: %v", err)
	}
	var report execenv.ArchiveVerifyCleanupReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("decode json report: %v (output=%q)", err, buf.String())
	}
	if !report.DryRun || report.ArchiveRoot != archiveRoot || report.Skipped != 1 {
		t.Fatalf("unexpected json report: %+v", report)
	}

	// Table output via MULTICA_ENVIRONMENT_ARCHIVE_DIR
	t.Setenv("MULTICA_ENVIRONMENT_ARCHIVE_DIR", archiveRoot)
	cmd2, buf2 := newArchiveCleanupTestCmd(t)
	_ = cmd2.Flags().Set("output", "table")
	if err := runDaemonArchiveCleanup(cmd2, nil); err != nil {
		t.Fatalf("table run failed: %v", err)
	}
	if !bytes.Contains(buf2.Bytes(), []byte("archive cleanup root="+archiveRoot)) {
		t.Fatalf("unexpected table output: %q", buf2.String())
	}

	// Invalid output format
	cmd3, _ := newArchiveCleanupTestCmd(t)
	_ = cmd3.Flags().Set("output", "yaml")
	if err := runDaemonArchiveCleanup(cmd3, nil); err == nil {
		t.Fatal("expected error for invalid output format")
	}

	// Transient pending file must survive untouched
	if _, err := os.Stat(pending); err != nil {
		t.Fatalf("transient pending file lost: %v", err)
	}
}
