//go:build !linux && !darwin && !windows

package gitclone

import (
	"os"
	"time"
)

func lockChangeTime(os.FileInfo) (time.Time, bool) { return time.Time{}, false }
