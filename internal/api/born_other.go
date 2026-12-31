//go:build !linux

package api

import (
	"errors"
	"time"
)

// born is only for the PC. A Mac runs the check of build.sh.
func born(string) (time.Time, error) { return time.Time{}, errors.ErrUnsupported }
