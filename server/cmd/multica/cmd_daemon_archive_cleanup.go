package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/spf13/cobra"
)

var daemonArchiveCleanupCmd = &cobra.Command{
	Use:   "archive-cleanup",
	Short: "Remove legacy verify directories from validated environment archives",
	RunE:  runDaemonArchiveCleanup,
}

func init() {
	flags := daemonArchiveCleanupCmd.Flags()
	flags.Bool("dry-run", false, "Validate and report without changing archives")
	flags.String("workspaces-root", "", "Override the workspaces root path")
	flags.String("archive-root", "", "Override the archive directory (default: MULTICA_ENVIRONMENT_ARCHIVE_DIR or <workspaces-root>/.environment-archive)")
	flags.String("output", "table", "Output format: table or json")
	daemonCmd.AddCommand(daemonArchiveCleanupCmd)
}

func runDaemonArchiveCleanup(cmd *cobra.Command, _ []string) error {
	workspacesRoot, _ := cmd.Flags().GetString("workspaces-root")
	archiveRoot, _ := cmd.Flags().GetString("archive-root")
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	output, _ := cmd.Flags().GetString("output")
	if output != "table" && output != "json" {
		return fmt.Errorf("invalid output format %q: use table or json", output)
	}
	if archiveRoot == "" {
		if envDir := strings.TrimSpace(os.Getenv("MULTICA_ENVIRONMENT_ARCHIVE_DIR")); envDir != "" && workspacesRoot == "" {
			if !filepath.IsAbs(envDir) {
				return fmt.Errorf("MULTICA_ENVIRONMENT_ARCHIVE_DIR must be absolute")
			}
			if info, err := os.Lstat(envDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("MULTICA_ENVIRONMENT_ARCHIVE_DIR must not be a symlink")
			}
			archiveRoot = envDir
		} else {
			profile := resolveProfile(cmd)
			var err error
			workspacesRoot, err = resolveDiskUsageRoot(inDaemonManagedExecutionContext(), profile, workspacesRoot)
			if err != nil {
				return fmt.Errorf("resolve workspaces root: %w", err)
			}
			archiveRoot = filepath.Join(workspacesRoot, ".environment-archive")
		}
	}
	report, err := execenv.CleanupEnvironmentArchiveVerify(context.Background(), archiveRoot, dryRun)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if output == "json" {
		if err := cli.PrintJSON(out, report); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(out, "archive cleanup root=%s dry_run=%t scanned=%d cleaned=%d unchanged=%d skipped=%d failed=%d reclaimable_bytes=%d freed_bytes=%d\n",
			report.ArchiveRoot, report.DryRun, report.Scanned, report.Cleaned, report.Unchanged, report.Skipped, report.Failed, report.ReclaimableBytes, report.Bytes)
		for _, action := range report.Actions {
			fmt.Fprintf(out, "archive=%s action=%s bytes=%d reason=%s\n", action.ArchiveID, action.Action, action.Bytes, action.Reason)
		}
	}
	if report.Failed > 0 {
		return fmt.Errorf("archive cleanup finished with %d failure(s)", report.Failed)
	}
	return nil
}
