package maintenance

import (
	"github.com/Battery233/sim-harbor/internal/fileops"
	"golang.org/x/sys/unix"
)

func requireSpace(path string, need int64) error {
	free, err := fileops.AvailableBytes(path)
	if err != nil {
		return err
	}
	if need < 0 || free < uint64(need) {
		return unix.ENOSPC
	}
	return nil
}
