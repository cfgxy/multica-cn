//go:build !darwin && !linux && !windows

package daemon

func environmentFreeBytes(string) (*uint64, error) { return nil, nil }

func sameFilesystem(string, string) (bool, error) { return true, nil }
