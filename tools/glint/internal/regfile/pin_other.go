//go:build !linux

package regfile

import "os"

// openPinned is for Linux only, which can open a file it has looked at
// (see pin_linux.go). Elsewhere openNoWait looks and opens in two steps.
func openPinned(string) (*os.File, int64, error, bool) { return nil, 0, nil, false }

func readPinned(string, []byte, int64) ([]byte, error, bool) { return nil, nil, false }

func streamPinned(string, []byte, func([]byte) bool) (int64, error, bool) { return 0, nil, false }
