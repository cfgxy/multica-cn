package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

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
	flags.String("archive-root", "", "Override the archive directory (default: <workspaces-root>/.environment-archive)")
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
		profile := resolveProfile(cmd)
		var err error
		workspacesRoot, err = resolveDiskUsageRoot(inDaemonManagedExecutionContext(), profile, workspacesRoot)
		if err != nil {
			return fmt.Errorf("resolve workspaces root: %w", err)
		}
		archiveRoot = filepath.Join(workspacesRoot, ".environment-archive")
	} else if workspacesRoot == "" {
		workspacesRoot = filepath.Dir(archiveRoot)
	}
	report, err := execenv.CleanupEnvironmentArchiveVerify(context.Background(), archiveRoot, dryRun)
	if err != nil {
		return err
	}
	if output == "json" {
		return cli.PrintJSON(os.Stdout, report)
	}
	fmt.Printf("archive cleanup root=%s dry_run=%t scanned=%d cleaned=%d bytes=%d\n", report.ArchiveRoot, report.DryRun, report.Scanned, report.Cleaned, report.Bytes)
	for _, action := range report.Actions {
		fmt.Printf("archive=%s action=%s bytes=%d reason=%s\n", action.ArchiveID, action.Action, action.Bytes, action.Reason)
	}
	return nil
}
