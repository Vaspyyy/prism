//go:build !linux

package probe

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

func listListeningPorts(includeUDP bool) ([]PortEntry, error) {
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		return nil, fmt.Errorf("lsof not found on PATH to inspect listening ports")
	}
	args := []string{"-iTCP", "-sTCP:LISTEN", "-nP", "-Fpcn"}
	if includeUDP {
		args = []string{"-i", "-nP", "-Fpcn"}
	}
	out, err := exec.Command(lsof, args...).Output()
	if err != nil && len(out) == 0 {
		// lsof exits 1 with no diagnostic when no sockets match.
		if e, ok := err.(*exec.ExitError); ok && e.ExitCode() == 1 && len(e.Stderr) == 0 {
			return []PortEntry{}, nil
		}
		return nil, err
	}
	var entries []PortEntry
	var curPID int
	var curCmd string
	for _, line := range strings.Split(string(out), "\n") {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			curPID, _ = strconv.Atoi(line[1:])
		case 'c':
			curCmd = line[1:]
		case 'n':
			spec := line[1:]
			idx := strings.LastIndex(spec, ":")
			if idx < 0 {
				continue
			}
			port, err := strconv.Atoi(spec[idx+1:])
			if err != nil || port <= 0 {
				continue
			}
			addr := strings.Trim(spec[:idx], "[]")
			entries = append(entries, PortEntry{
				Port:  port,
				Proto: "tcp",
				Addr:  addr,
				PID:   curPID,
				Cmd:   curCmd,
			})
		}
	}
	return entries, nil
}
