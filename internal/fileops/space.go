package fileops

import "golang.org/x/sys/unix"

// DataReserve is the free space to preserve on the data filesystem when
// accepting optional writes. Other applications may change it concurrently.
const DataReserve = 512 << 20

func AvailableBytes(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}
