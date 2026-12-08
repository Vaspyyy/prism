//go:build unix

package img

import (
	"os"

	"golang.org/x/sys/unix"
)

// CellAspect returns the terminal's cell height/width ratio in pixels via
// TIOCGWINSZ (zero round-trip latency). Falls back to 2.0 when unavailable.
func CellAspect() float64 {
	for _, fd := range []int{int(os.Stdout.Fd()), int(os.Stderr.Fd())} {
		ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
		if err == nil && ws.Col > 0 && ws.Row > 0 && ws.Xpixel > 0 && ws.Ypixel > 0 {
			cw := float64(ws.Xpixel) / float64(ws.Col)
			ch := float64(ws.Ypixel) / float64(ws.Row)
			if ratio := ch / cw; ratio > 0.5 && ratio < 4.0 {
				return ratio
			}
		}
	}
	return 2.0
}
