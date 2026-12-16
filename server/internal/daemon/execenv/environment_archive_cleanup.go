package execenv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ArchiveVerifyCleanupAction records one auditable decision made by
// CleanupEnvironmentArchiveVerify. Actions include skipped archives so an
// operator can distinguish an invalid or unsafe entry from an archive that had
// nothing left to clean.
type ArchiveVerifyCleanupAction struct {
	ArchiveID string `json:"archive_id"`
	Action    string `json:"action"`
	Reason    string `json:"reason"`
	Bytes     int64  `json:"bytes"`
}

// ArchiveVerifyCleanupReport is the bounded result of an old-format cleanup.
type ArchiveVerifyCleanupReport struct {
	ArchiveRoot      string                       `json:"archive_root"`
	DryRun           bool                         `json:"dry_run"`
	Actions          []ArchiveVerifyCleanupAction `json:"actions"`
	Scanned          int                          `json:"scanned"`
	Cleaned          int                          `json:"cleaned"`
	Unchanged        int                          `json:"unchanged"`
	Skipped          int                          `json:"skipped"`
	Failed           int                          `json:"failed"`
	ReclaimableBytes int64                        `json:"reclaimable_bytes"`
	Bytes            int64                        `json:"bytes"`
}

// CleanupEnvironmentArchiveVerify removes only the temporary verify subtree
// from valid, published archives. It never follows a symlink at the archive
// root, archive entry, or verify entry, and ignores pending/restore/non-archive
// names. dryRun performs the same validation and accounting without writes.
func CleanupEnvironmentArchiveVerify(ctx context.Context, archiveRoot string, dryRun bool) (ArchiveVerifyCleanupReport, error) {
	report := ArchiveVerifyCleanupReport{ArchiveRoot: archiveRoot, DryRun: dryRun, Actions: []ArchiveVerifyCleanupAction{}}
	info, err := os.Lstat(archiveRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return report, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return report, errors.New("archive root is not a real directory")
	}
	root, err := os.OpenRoot(archiveRoot)
	if err != nil {
		return report, err
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return report, err
	}
	entries, err := directory.ReadDir(-1)
	directory.Close()
	if err != nil {
		return report, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".pending-") || strings.HasPrefix(name, ".restore-") {
			report.Skipped++
			report.Actions = append(report.Actions, ArchiveVerifyCleanupAction{
				ArchiveID: name,
				Action:    "skipped",
				Reason:    "transient_staging_directory",
			})
			continue
		}
		if strings.HasPrefix(name, ".") || !validEnvironmentArchiveID(name) {
			report.Skipped++
			report.Actions = append(report.Actions, ArchiveVerifyCleanupAction{
				ArchiveID: name,
				Action:    "skipped",
				Reason:    "non_archive_entry",
			})
			continue
		}
		report.Scanned++
		action := ArchiveVerifyCleanupAction{ArchiveID: name}
		entryInfo, err := root.Lstat(name)
		if err != nil {
			action.Action, action.Reason = "skipped", "archive entry unavailable"
			report.Skipped++
			report.Actions = append(report.Actions, action)
			continue
		}
		if !entryInfo.IsDir() || entryInfo.Mode()&os.ModeSymlink != 0 {
			action.Action, action.Reason = "skipped", "archive entry is a symlink or not a directory"
			report.Skipped++
			report.Actions = append(report.Actions, action)
			continue
		}
		archive, err := root.OpenRoot(name)
		if err != nil {
			action.Action, action.Reason = "skipped", "archive entry cannot be opened"
			report.Skipped++
			report.Actions = append(report.Actions, action)
			continue
		}
		manifest, err := readEnvironmentArchiveFromRoot(archive, name)
		if err == nil {
			err = verifyEnvironmentArchiveRoot(ctx, archive, manifest)
		}
		if err == nil {
			err = verifyArchiveGitRecoveryStructure(archive, manifest)
		}
		if err != nil {
			action.Action, action.Reason = "skipped", "archive failed structural verification: "+err.Error()
			archive.Close()
			report.Skipped++
			report.Actions = append(report.Actions, action)
			continue
		}
		verifyInfo, verifyErr := archive.Lstat("verify")
		if errors.Is(verifyErr, os.ErrNotExist) {
			action.Action, action.Reason = "unchanged", "verify directory is absent"
			archive.Close()
			report.Unchanged++
			report.Actions = append(report.Actions, action)
			continue
		}
		if verifyErr != nil {
			action.Action, action.Reason = "skipped", "verify entry cannot be inspected"
			archive.Close()
			report.Skipped++
			report.Actions = append(report.Actions, action)
			continue
		}
		if verifyInfo.Mode()&os.ModeSymlink != 0 || !verifyInfo.IsDir() {
			action.Action, action.Reason = "skipped", "verify entry is a symlink or not a directory"
			archive.Close()
			report.Skipped++
			report.Actions = append(report.Actions, action)
			continue
		}
		action.Bytes = archiveTreeSize(archive, "verify")
		report.ReclaimableBytes += action.Bytes
		if dryRun {
			action.Action, action.Reason = "would_remove", "validated legacy verify directory"
		} else if err := archive.RemoveAll("verify"); err != nil {
			action.Action, action.Reason = "failed", fmt.Sprintf("remove verify directory: %v", err)
			report.Failed++
		} else if _, err := archive.Lstat("verify"); !errors.Is(err, os.ErrNotExist) {
			action.Action, action.Reason = "failed", "verify directory remains after removal"
			report.Failed++
		} else {
			action.Action, action.Reason = "removed", "validated legacy verify directory"
			report.Cleaned++
			report.Bytes += action.Bytes
		}
		archive.Close()
		report.Actions = append(report.Actions, action)
	}
	return report, nil
}

func verifyArchiveGitRecoveryStructure(archive *os.Root, manifest EnvironmentArchive) error {
	if len(manifest.Repositories) == 0 {
		return nil
	}
	gitInfo, err := archive.Lstat("git")
	if err != nil || !gitInfo.IsDir() || gitInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("missing git recovery directory")
	}
	for _, repository := range manifest.Repositories {
		recoveryRel := filepath.FromSlash(repository.RecoveryPath)
		repoInfo, err := archive.Lstat(recoveryRel)
		if err != nil || !repoInfo.IsDir() || repoInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("missing recovery directory %s", repository.RecoveryPath)
		}
		packInfo, err := archive.Lstat(filepath.Join(recoveryRel, "objects.pack"))
		if err != nil || !packInfo.Mode().IsRegular() {
			return fmt.Errorf("missing pack file in %s", repository.RecoveryPath)
		}
	}
	return nil
}

// RemoveEnvironmentArchive removes one validated archive directory. It is
// intended for rolling back a newly-created archive before source reclamation.
func RemoveEnvironmentArchive(workspacesRoot, archiveRoot, id string) error {
	if !validEnvironmentArchiveID(id) {
		return errors.New("invalid archive id")
	}
	if archiveRoot == "" {
		archiveRoot = filepath.Join(workspacesRoot, environmentArchiveDir)
	}
	parent, err := environmentArchiveParentAt(archiveRoot)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.RemoveAll(id)
}

func archiveTreeSize(root *os.Root, path string) int64 {
	var total int64
	_ = fs.WalkDir(root.FS(), path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func readEnvironmentArchiveFromRoot(archive *os.Root, id string) (EnvironmentArchive, error) {
	var manifest EnvironmentArchive
	data, err := readReviewArchiveReceipt(archive, "manifest.json")
	if err != nil {
		return manifest, err
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return manifest, err
	}
	if manifest.Version != 1 || manifest.ID != id || manifest.Owner.TaskID == "" || manifest.Owner.WorkspaceID == "" || !validArchivedRoot(filepath.FromSlash(manifest.RelativeRoot)) || !validEnvironmentArchiveID(manifest.PayloadSHA) || manifest.PayloadBytes <= 0 || manifest.LogicalBytes < 0 || manifest.EntryCount < 1 {
		return manifest, errors.New("invalid environment archive manifest")
	}
	seen := make(map[string]bool)
	for index, repository := range manifest.Repositories {
		if !filepath.IsLocal(filepath.FromSlash(repository.Path)) || repository.RecoveryPath != fmt.Sprintf("git/%d", index) || seen[repository.Path] || (repository.ObjectFormat != "sha1" && repository.ObjectFormat != "sha256") {
			return manifest, errors.New("invalid archived repository path")
		}
		seen[repository.Path] = true
	}
	return manifest, nil
}
