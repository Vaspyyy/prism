//go:build linux

package probe

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// listListeningPorts reads /proc/net/tcp{,6} (and optionally udp{,6}) and maps
// socket inodes to PID, cmdline, and cwd via /proc/<pid>/fd in pure Go (<5 ms).
func listListeningPorts(includeUDP bool) ([]PortEntry, error) {
	type rawSock struct {
		proto string
		addr  string
		port  int
		inode string
	}
	var socks []rawSock

	tables := []struct {
		path  string
		proto string
		isTCP bool
		isV6  bool
	}{
		{"/proc/net/tcp", "tcp", true, false},
		{"/proc/net/tcp6", "tcp6", true, true},
	}
	if includeUDP {
		tables = append(tables,
			struct {
				path  string
				proto string
				isTCP bool
				isV6  bool
			}{"/proc/net/udp", "udp", false, false},
			struct {
				path  string
				proto string
				isTCP bool
				isV6  bool
			}{"/proc/net/udp6", "udp6", false, true},
		)
	}

	neededInodes := make(map[string]bool)
	for _, tbl := range tables {
		data, err := os.ReadFile(tbl.path)
		if err != nil {
			continue
		}
		for idx, line := range strings.Split(string(data), "\n") {
			if idx == 0 {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			state := fields[3]
			// TCP_LISTEN == 0A; UDP bound sockets are 07 (CLOSE/unconnected listen).
			if tbl.isTCP && state != "0A" {
				continue
			}
			if !tbl.isTCP && state != "07" {
				continue
			}
			addr, port, ok := parseProcAddr(fields[1], tbl.isV6)
			if !ok || port == 0 {
				continue
			}
			inode := fields[9]
			socks = append(socks, rawSock{proto: tbl.proto, addr: addr, port: port, inode: inode})
			if inode != "" && inode != "0" {
				neededInodes[inode] = true
			}
		}
	}

	inodeProc := mapSocketInodesToProcs(neededInodes)

	seen := make(map[string]bool)
	var out []PortEntry
	for _, s := range socks {
		info := inodeProc[s.inode]
		key := fmt.Sprintf("%s:%s:%d:%d", s.proto, s.addr, s.port, info.pid)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, PortEntry{
			Port:  s.port,
			Proto: s.proto,
			Addr:  s.addr,
			PID:   info.pid,
			Cmd:   info.cmd,
			Cwd:   info.cwd,
		})
	}
	return out, nil
}

type procMeta struct {
	pid int
	cmd string
	cwd string
}

func mapSocketInodesToProcs(wanted map[string]bool) map[string]procMeta {
	out := make(map[string]procMeta, len(wanted))
	if len(wanted) == 0 {
		return out
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, p := range procs {
		if !p.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		fdDir := filepath.Join("/proc", p.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		var matched []string
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if strings.HasPrefix(link, "socket:[") && strings.HasSuffix(link, "]") {
				inode := link[len("socket:[") : len(link)-1]
				if wanted[inode] {
					matched = append(matched, inode)
				}
			}
		}
		if len(matched) == 0 {
			continue
		}
		meta := readProcMeta(pid)
		for _, inode := range matched {
			if _, exists := out[inode]; !exists {
				out[inode] = meta
			}
		}
		if len(out) >= len(wanted) {
			break
		}
	}
	return out
}

func readProcMeta(pid int) procMeta {
	base := fmt.Sprintf("/proc/%d", pid)
	var cmd string
	if raw, err := os.ReadFile(filepath.Join(base, "cmdline")); err == nil && len(raw) > 0 {
		parts := bytes.Split(bytes.TrimRight(raw, "\x00"), []byte{0})
		var args []string
		for i, p := range parts {
			if len(p) == 0 {
				continue
			}
			s := string(p)
			if i == 0 {
				s = filepath.Base(s)
			}
			args = append(args, s)
			if len(args) >= 4 {
				break
			}
		}
		cmd = strings.Join(args, " ")
	}
	if cmd == "" {
		if raw, err := os.ReadFile(filepath.Join(base, "comm")); err == nil {
			cmd = strings.TrimSpace(string(raw))
		}
	}
	cwd, _ := os.Readlink(filepath.Join(base, "cwd"))
	return procMeta{pid: pid, cmd: cmd, cwd: cwd}
}

func parseProcAddr(s string, isV6 bool) (string, int, bool) {
	ipHex, portHex, ok := strings.Cut(s, ":")
	if !ok {
		return "", 0, false
	}
	p64, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return "", 0, false
	}
	b, err := hex.DecodeString(ipHex)
	if err != nil {
		return "", 0, false
	}
	if !isV6 && len(b) == 4 {
		// Linux /proc/net/tcp stores IPv4 in host (little-endian on x86/arm64) 32-bit word order.
		ip := net.IPv4(b[3], b[2], b[1], b[0])
		return ip.String(), int(p64), true
	}
	if isV6 && len(b) == 16 {
		ip := make(net.IP, 16)
		for g := 0; g < 16; g += 4 {
			ip[g] = b[g+3]
			ip[g+1] = b[g+2]
			ip[g+2] = b[g+1]
			ip[g+3] = b[g]
		}
		return ip.String(), int(p64), true
	}
	return "", 0, false
}
