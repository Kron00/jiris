package api

import (
	"time"

	"golang.org/x/sys/unix"
)

// born says when a file was made. Its time of change is another one: each update writes into the file again.
func born(path string) (time.Time, error) {
	var info unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BTIME|unix.STATX_MTIME, &info); err != nil {
		return time.Time{}, err
	}
	at := info.Btime
	if info.Mask&unix.STATX_BTIME == 0 {
		at = info.Mtime
	}
	return time.Unix(at.Sec, int64(at.Nsec)), nil
}
