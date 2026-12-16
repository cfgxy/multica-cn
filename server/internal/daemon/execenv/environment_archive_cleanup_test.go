package execenv

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestCleanupEnvironmentArchiveVerifyOldFormatDryRunIdempotentAndSymlinkSafe(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	workspace := t.TempDir()
	root := filepath.Join(workspace, "ws", "task")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeEnvRootOwner(root, "workspace", "task"); err != nil {
		t.Fatal(err)
	}
	source := newTestRepo(t)
	checkout := filepath.Join(root, "worktree")
	gitRun(t, source, "worktree", "add", "-b", "agent/legacy", checkout)
	gitRun(t, checkout, "-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-m", "legacy commit")
	if err := os.WriteFile(filepath.Join(checkout, "tracked.txt"), []byte("staged\n"), 0644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, checkout, "add", "tracked.txt")
	if err := os.WriteFile(filepath.Join(checkout, "tracked.txt"), []byte("unstaged\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "untracked.txt"), []byte("untracked\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "output"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "output", "report.txt"), []byte("legacy report"), 0600); err != nil {
		t.Fatal(err)
	}

	wantHead := gitRun(t, checkout, "rev-parse", "HEAD")
	wantStatus := gitRun(t, checkout, "status", "--porcelain", "--untracked-files=all")
	wantStaged := gitRun(t, checkout, "diff", "--cached")

	rev, err := EnvironmentArchiveRevision(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	legacyID := strings.Repeat("1", 64)
	if _, err := CaptureEnvironmentArchive(t.Context(), EnvironmentArchiveRequest{
		WorkspacesRoot: workspace, EnvRoot: root, ID: legacyID, Revision: rev,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ReclaimEnvironmentArchive(t.Context(), workspace, legacyID); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}

	archiveRoot := filepath.Join(workspace, environmentArchiveDir)
	legacyDir := filepath.Join(archiveRoot, legacyID)

	// Simulate an old-format published archive that still retains verify/
	// including a symlink inside verify/ pointing to an external sentinel dir.
	externalDir := t.TempDir()
	nestedTarget := filepath.Join(externalDir, "nested-target")
	if err := os.MkdirAll(nestedTarget, 0700); err != nil {
		t.Fatal(err)
	}
	nestedSentinel := filepath.Join(nestedTarget, "keep.txt")
	if err := os.WriteFile(nestedSentinel, []byte("keep-nested"), 0600); err != nil {
		t.Fatal(err)
	}
	legacyVerifyRepo := filepath.Join(legacyDir, "verify", "0", "worktree")
	if err := os.MkdirAll(legacyVerifyRepo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyVerifyRepo, "blob.bin"), []byte(strings.Repeat("v", 4096)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nestedTarget, filepath.Join(legacyDir, "verify", "escape-link")); err != nil {
		t.Fatal(err)
	}

	manifestSHA := fileSHA256(t, filepath.Join(legacyDir, "manifest.json"))
	payloadSHA := fileSHA256(t, filepath.Join(legacyDir, "environment.tar.gz"))
	packSHA := fileSHA256(t, filepath.Join(legacyDir, "git", "0", "objects.pack"))

	// Verify old-format archive restores cleanly BEFORE cleanup.
	if _, err := RestoreEnvironmentArchive(t.Context(), workspace, legacyID, "", ""); err != nil {
		t.Fatalf("restore before cleanup failed: %v", err)
	}
	if actual := gitRun(t, checkout, "rev-parse", "HEAD"); actual != wantHead {
		t.Fatalf("head before cleanup: %s != %s", actual, wantHead)
	}
	if actual := gitRun(t, checkout, "status", "--porcelain", "--untracked-files=all"); actual != wantStatus {
		t.Fatalf("status before cleanup:\n%s\n!=\n%s", actual, wantStatus)
	}
	if actual := gitRun(t, checkout, "diff", "--cached"); actual != wantStaged {
		t.Fatalf("staged diff before cleanup:\n%s\n!=\n%s", actual, wantStaged)
	}
	if data, err := os.ReadFile(filepath.Join(root, "output", "report.txt")); err != nil || string(data) != "legacy report" {
		t.Fatalf("output before cleanup: %q %v", data, err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	// Create an already-clean valid archive.
	cleanID := strings.Repeat("2", 64)
	cleanSrc := filepath.Join(workspace, "ws", "clean-task")
	if err := os.MkdirAll(cleanSrc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeEnvRootOwner(cleanSrc, "workspace", "clean-task"); err != nil {
		t.Fatal(err)
	}
	cleanRev, err := EnvironmentArchiveRevision(t.Context(), cleanSrc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureEnvironmentArchive(t.Context(), EnvironmentArchiveRequest{
		WorkspacesRoot: workspace, EnvRoot: cleanSrc, ID: cleanID, Revision: cleanRev,
	}); err != nil {
		t.Fatal(err)
	}

	// Create transient .pending-* and .restore-* directories that must never be touched.
	pendingFile := filepath.Join(archiveRoot, ".pending-live", "verify", "keep.txt")
	restoreFile := filepath.Join(archiveRoot, ".restore-live", "verify", "keep.txt")
	for _, p := range []string{pendingFile, restoreFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("transient"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Create corrupted archive (bad tar.gz) carrying verify/: must be skipped.
	corruptID := strings.Repeat("3", 64)
	corruptSrc := filepath.Join(workspace, "ws", "corrupt-task")
	if err := os.MkdirAll(corruptSrc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeEnvRootOwner(corruptSrc, "workspace", "corrupt-task"); err != nil {
		t.Fatal(err)
	}
	corruptRev, err := EnvironmentArchiveRevision(t.Context(), corruptSrc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureEnvironmentArchive(t.Context(), EnvironmentArchiveRequest{
		WorkspacesRoot: workspace, EnvRoot: corruptSrc, ID: corruptID, Revision: corruptRev,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveRoot, corruptID, "environment.tar.gz"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	corruptVerifyFile := filepath.Join(archiveRoot, corruptID, "verify", "keep.txt")
	if err := os.MkdirAll(filepath.Dir(corruptVerifyFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptVerifyFile, []byte("keep-corrupt"), 0600); err != nil {
		t.Fatal(err)
	}

	// Create archive missing git/0 recovery directory: must be skipped.
	missingGitID := strings.Repeat("4", 64)
	if err := copyDirForTest(t, legacyDir, filepath.Join(archiveRoot, missingGitID)); err != nil {
		t.Fatal(err)
	}
	// Rewrite manifest ID inside missingGitID so manifest.ID matches directory name.
	manifestBytes, err := os.ReadFile(filepath.Join(archiveRoot, missingGitID, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	updatedManifest := strings.ReplaceAll(string(manifestBytes), legacyID, missingGitID)
	if err := os.WriteFile(filepath.Join(archiveRoot, missingGitID, "manifest.json"), []byte(updatedManifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(archiveRoot, missingGitID, "git")); err != nil {
		t.Fatal(err)
	}
	missingGitVerify := filepath.Join(archiveRoot, missingGitID, "verify", "0", "worktree", "blob.bin")
	if _, err := os.Stat(missingGitVerify); err != nil {
		t.Fatal(err)
	}

	// Create symlinked archive entry and symlinked verify entry traps.
	symlinkArchiveTarget := filepath.Join(externalDir, "symlink-archive")
	if err := os.MkdirAll(filepath.Join(symlinkArchiveTarget, "verify"), 0700); err != nil {
		t.Fatal(err)
	}
	symlinkArchiveSentinel := filepath.Join(symlinkArchiveTarget, "verify", "sentinel.txt")
	if err := os.WriteFile(symlinkArchiveSentinel, []byte("do-not-delete"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symlinkArchiveTarget, filepath.Join(archiveRoot, strings.Repeat("5", 64))); err != nil {
		t.Fatal(err)
	}

	symlinkVerifyID := strings.Repeat("6", 64)
	if err := os.MkdirAll(filepath.Join(archiveRoot, symlinkVerifyID), 0700); err != nil {
		t.Fatal(err)
	}
	cleanData, err := os.ReadFile(filepath.Join(archiveRoot, cleanID, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveRoot, symlinkVerifyID, "manifest.json"), []byte(strings.ReplaceAll(string(cleanData), cleanID, symlinkVerifyID)), 0600); err != nil {
		t.Fatal(err)
	}
	payloadBytes, err := os.ReadFile(filepath.Join(archiveRoot, cleanID, "environment.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveRoot, symlinkVerifyID, "environment.tar.gz"), payloadBytes, 0600); err != nil {
		t.Fatal(err)
	}
	symlinkVerifyTarget := filepath.Join(externalDir, "symlink-verify-target")
	if err := os.MkdirAll(symlinkVerifyTarget, 0700); err != nil {
		t.Fatal(err)
	}
	symlinkVerifySentinel := filepath.Join(symlinkVerifyTarget, "sentinel.txt")
	if err := os.WriteFile(symlinkVerifySentinel, []byte("do-not-delete"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symlinkVerifyTarget, filepath.Join(archiveRoot, symlinkVerifyID, "verify")); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run must perform zero mutations and report reclaimable bytes.
	dryReport, err := CleanupEnvironmentArchiveVerify(t.Context(), archiveRoot, true)
	if err != nil {
		t.Fatalf("dry-run cleanup failed: %v", err)
	}
	if !dryReport.DryRun || dryReport.Cleaned != 0 || dryReport.Bytes != 0 || dryReport.ReclaimableBytes < 4096 || dryReport.Failed != 0 {
		t.Fatalf("unexpected dry-run report: %+v", dryReport)
	}
	if _, err := os.Lstat(filepath.Join(legacyDir, "verify")); err != nil {
		t.Fatalf("dry-run removed verify directory: %v", err)
	}
	foundWouldRemove := false
	for _, act := range dryReport.Actions {
		if act.ArchiveID == legacyID && act.Action == "would_remove" && act.Bytes >= 4096 {
			foundWouldRemove = true
		}
	}
	if !foundWouldRemove {
		t.Fatalf("dry-run did not audit legacy archive would_remove: %+v", dryReport.Actions)
	}

	// 2. Apply cleanup: only legacyID verify/ is removed; everything else is preserved.
	applyReport, err := CleanupEnvironmentArchiveVerify(t.Context(), archiveRoot, false)
	if err != nil {
		t.Fatalf("apply cleanup failed: %v", err)
	}
	if applyReport.DryRun || applyReport.Cleaned != 1 || applyReport.Bytes < 4096 || applyReport.Failed != 0 || applyReport.Unchanged != 1 {
		t.Fatalf("unexpected apply report: %+v", applyReport)
	}
	if _, err := os.Lstat(filepath.Join(legacyDir, "verify")); !os.IsNotExist(err) {
		t.Fatalf("legacy verify directory still present: %v", err)
	}
	if got := fileSHA256(t, filepath.Join(legacyDir, "manifest.json")); got != manifestSHA {
		t.Fatalf("manifest.json modified: %s != %s", got, manifestSHA)
	}
	if got := fileSHA256(t, filepath.Join(legacyDir, "environment.tar.gz")); got != payloadSHA {
		t.Fatalf("environment.tar.gz modified: %s != %s", got, payloadSHA)
	}
	if got := fileSHA256(t, filepath.Join(legacyDir, "git", "0", "objects.pack")); got != packSHA {
		t.Fatalf("objects.pack modified: %s != %s", got, packSHA)
	}

	// Untouched guarantees: .pending-*, .restore-*, corrupted archive, missing-git archive, and all symlink targets.
	for _, preserved := range []string{pendingFile, restoreFile, corruptVerifyFile, missingGitVerify, nestedSentinel, symlinkArchiveSentinel, symlinkVerifySentinel} {
		if _, err := os.Stat(preserved); err != nil {
			t.Fatalf("protected path %s was modified or removed: %v", preserved, err)
		}
	}

	// 3. Second run must be idempotent: zero cleaned, zero bytes, zero failures.
	secondReport, err := CleanupEnvironmentArchiveVerify(t.Context(), archiveRoot, false)
	if err != nil {
		t.Fatalf("idempotent cleanup failed: %v", err)
	}
	if secondReport.Cleaned != 0 || secondReport.Bytes != 0 || secondReport.Failed != 0 || secondReport.Unchanged != 2 {
		t.Fatalf("cleanup was not idempotent: %+v", secondReport)
	}

	// 4. Verify & Restore after cleanup: full Git state, staged, unstaged, untracked, and outputs must survive!
	if err := VerifyEnvironmentArchive(t.Context(), workspace, legacyID); err != nil {
		t.Fatalf("verify after cleanup failed: %v", err)
	}
	if _, err := RestoreEnvironmentArchive(t.Context(), workspace, legacyID, "", ""); err != nil {
		t.Fatalf("restore after cleanup failed: %v", err)
	}
	if actual := gitRun(t, checkout, "rev-parse", "HEAD"); actual != wantHead {
		t.Fatalf("head after cleanup: %s != %s", actual, wantHead)
	}
	if actual := gitRun(t, checkout, "status", "--porcelain", "--untracked-files=all"); actual != wantStatus {
		t.Fatalf("status after cleanup:\n%s\n!=\n%s", actual, wantStatus)
	}
	if actual := gitRun(t, checkout, "diff", "--cached"); actual != wantStaged {
		t.Fatalf("staged diff after cleanup:\n%s\n!=\n%s", actual, wantStaged)
	}
	if data, err := os.ReadFile(filepath.Join(root, "output", "report.txt")); err != nil || string(data) != "legacy report" {
		t.Fatalf("output after cleanup: %q %v", data, err)
	}
}

func TestCleanupEnvironmentArchiveVerifyRejectsSymlinkRoot(t *testing.T) {
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	if err := os.MkdirAll(realRoot, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(realRoot, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	linkRoot := filepath.Join(base, "link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := CleanupEnvironmentArchiveVerify(t.Context(), linkRoot, false); err == nil {
		t.Fatal("expected symlinked archive root to be rejected")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("symlink root target touched: %v", err)
	}
}

func copyDirForTest(t *testing.T, src, dst string) error {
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
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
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
