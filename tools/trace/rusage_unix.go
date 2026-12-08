//go:build unix

package trace

import (
	"os"
	"runtime"
	"syscall"
	"time"
)

func extractRusage(ps *os.ProcessState) (userDur, sysDur time.Duration, maxRSSBytes int64) {
	if ps == nil {
		return 0, 0, 0
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil {
		return ps.UserTime(), ps.SystemTime(), 0
	}
	userDur = time.Duration(ru.Utime.Sec)*time.Second + time.Duration(ru.Utime.Usec)*time.Microsecond
	sysDur = time.Duration(ru.Stime.Sec)*time.Second + time.Duration(ru.Stime.Usec)*time.Microsecond
	if runtime.GOOS == "darwin" {
		maxRSSBytes = int64(ru.Maxrss) // macOS reports bytes
	} else {
		maxRSSBytes = int64(ru.Maxrss) * 1024 // Linux/BSD reports KiB
	}
	return userDur, sysDur, maxRSSBytes
}
