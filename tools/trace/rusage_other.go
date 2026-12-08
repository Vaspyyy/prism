//go:build !unix

package trace

import (
	"os"
	"time"
)

func extractRusage(ps *os.ProcessState) (userDur, sysDur time.Duration, maxRSSBytes int64) {
	if ps == nil {
		return 0, 0, 0
	}
	return ps.UserTime(), ps.SystemTime(), 0
}
