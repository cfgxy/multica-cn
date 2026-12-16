package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type localArchiveEntry struct {
	id        string
	dirBytes  int64
	createdAt time.Time
	evicted   bool
}

func (d *Daemon) canEvictLocalArchive(ctx context.Context, policy protocol.EnvironmentPolicy, archiveID string) bool {
	if policy.AllowExternalEviction {
		return true
	}
	if d.cfg.EnvironmentArchiveReplicaDir == "" {
		return false
	}
	return execenv.VerifyEnvironmentArchiveAt(ctx, d.cfg.WorkspacesRoot, d.cfg.EnvironmentArchiveReplicaDir, archiveID) == nil
}

// enforceLocalArchiveLimits applies retention and local quota limits to
// archiveRoot. It never deletes an unverified or unauthorized archive: local
// eviction is allowed only when AllowExternalEviction is explicitly enabled or
// a verified copy exists at EnvironmentArchiveReplicaDir.
func (d *Daemon) enforceLocalArchiveLimits(ctx context.Context, scope environmentOperationScope, policy protocol.EnvironmentPolicy, archiveRoot string, incomingBytes int64) (int, int64, string) {
	if policy.ArchiveRetentionHours <= 0 && policy.MaxArchiveBytes <= 0 {
		return 0, 0, ""
	}
	info, err := os.Lstat(archiveRoot)
	if errors.Is(err, os.ErrNotExist) {
		if policy.MaxArchiveBytes > 0 && incomingBytes > policy.MaxArchiveBytes {
			return 0, 0, "archive_quota_exceeded"
		}
		return 0, 0, ""
	}
	if err != nil || !info.IsDir() || info.Mode()&linkedDirModes != 0 {
		return 0, 0, "archive_unavailable"
	}
	entries, err := os.ReadDir(archiveRoot)
	if err != nil {
		return 0, 0, "archive_unavailable"
	}

	var totalBytes int64
	candidates := make([]localArchiveEntry, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			return 0, 0, "unavailable"
		}
		name := entry.Name()
		if !entry.IsDir() || entry.Type()&linkedDirModes != 0 || strings.HasPrefix(name, ".") {
			continue
		}
		manifest, err := execenv.ReadEnvironmentArchiveAt(d.cfg.WorkspacesRoot, archiveRoot, name)
		if err != nil {
			continue
		}
		entryBytes := dirSize(filepath.Join(archiveRoot, name))
		totalBytes += entryBytes
		if manifest.Profile != d.cfg.Profile || manifest.BackendURL != d.cfg.ServerBaseURL {
			continue
		}
		if scope.WorkspaceID != "" && manifest.Owner.WorkspaceID != scope.WorkspaceID {
			continue
		}
		candidates = append(candidates, localArchiveEntry{
			id:        name,
			dirBytes:  entryBytes,
			createdAt: manifest.CreatedAt,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].createdAt.Equal(candidates[j].createdAt) {
			return candidates[i].id < candidates[j].id
		}
		return candidates[i].createdAt.Before(candidates[j].createdAt)
	})

	evicted := 0
	var evictedBytes int64
	if policy.ArchiveRetentionHours > 0 {
		cutoff := time.Now().UTC().Add(-time.Duration(policy.ArchiveRetentionHours) * time.Hour)
		for index := range candidates {
			if ctx.Err() != nil {
				break
			}
			if candidates[index].createdAt.After(cutoff) {
				continue
			}
			if !d.canEvictLocalArchive(ctx, policy, candidates[index].id) {
				continue
			}
			if err := execenv.RemoveEnvironmentArchive(d.cfg.WorkspacesRoot, archiveRoot, candidates[index].id); err == nil {
				candidates[index].evicted = true
				totalBytes -= candidates[index].dirBytes
				evicted++
				evictedBytes += candidates[index].dirBytes
			}
		}
	}

	if policy.MaxArchiveBytes > 0 && totalBytes+incomingBytes > policy.MaxArchiveBytes {
		for index := range candidates {
			if totalBytes+incomingBytes <= policy.MaxArchiveBytes {
				break
			}
			if candidates[index].evicted {
				continue
			}
			if !d.canEvictLocalArchive(ctx, policy, candidates[index].id) {
				continue
			}
			if err := execenv.RemoveEnvironmentArchive(d.cfg.WorkspacesRoot, archiveRoot, candidates[index].id); err == nil {
				candidates[index].evicted = true
				totalBytes -= candidates[index].dirBytes
				evicted++
				evictedBytes += candidates[index].dirBytes
			}
		}
	}

	if policy.MaxArchiveBytes > 0 && totalBytes+incomingBytes > policy.MaxArchiveBytes {
		return evicted, evictedBytes, "archive_quota_exceeded"
	}
	return evicted, evictedBytes, ""
}
