// Package fileops publishes completed files without replacing an existing target.
package fileops

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Publish moves a completed temporary file to its final name on the same
// filesystem. Prefer exclusive rename, including on volumes without hard links.
func Publish(pending, target string) error {
	err := renameExclusive(pending, target)
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EINVAL) {
		return err
	}
	if err := os.Link(pending, target); err != nil {
		return err
	}
	return os.Remove(pending)
}
