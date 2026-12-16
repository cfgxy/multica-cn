//go:build windows

package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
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
	pointer, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return nil, err
	}
	var available, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(pointer, &available, &total, &free); err != nil {
		return nil, err
	}
	return &available, nil
}

func sameFilesystem(pathA, pathB string) (bool, error) {
	absA, err := filepath.Abs(pathA)
	if err != nil {
		return false, err
	}
	absB, err := filepath.Abs(pathB)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(filepath.VolumeName(absA), filepath.VolumeName(absB)), nil
}
