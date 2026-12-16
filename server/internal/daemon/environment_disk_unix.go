//go:build darwin || linux

package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func existingAncestor(path string) (string, error) {
	cur := filepath.Clean(path)
	for {
		if _, err := os.Lstat(cur); err == nil {
			return cur, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur, os.ErrNotExist
		}
		cur = parent
	}
}

func environmentFreeBytes(path string) (*uint64, error) {
	target, err := existingAncestor(path)
	if err != nil {
		return nil, err
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(target, &stat); err != nil {
		return nil, err
	}
	value := uint64(stat.Bavail) * uint64(stat.Bsize)
	return &value, nil
}

func sameFilesystem(pathA, pathB string) (bool, error) {
	a, err := existingAncestor(pathA)
	if err != nil {
		return false, err
	}
	b, err := existingAncestor(pathB)
	if err != nil {
		return false, err
	}
	var statA, statB syscall.Stat_t
	if err := syscall.Stat(a, &statA); err != nil {
		return false, err
	}
	if err := syscall.Stat(b, &statB); err != nil {
		return false, err
	}
	return statA.Dev == statB.Dev, nil
}
