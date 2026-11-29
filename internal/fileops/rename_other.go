//go:build !darwin && !linux

package fileops

import "golang.org/x/sys/unix"

func renameExclusive(pending, target string) error { return unix.ENOSYS }
