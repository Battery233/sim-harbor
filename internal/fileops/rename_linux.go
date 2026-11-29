package fileops

import "golang.org/x/sys/unix"

func renameExclusive(pending, target string) error {
	return unix.Renameat2(unix.AT_FDCWD, pending, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE)
}
