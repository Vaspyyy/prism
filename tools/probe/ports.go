package probe

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/Vaspyyy/prism/report"
)

// PortEntry describes one listening local server socket.
type PortEntry struct {
	Port  int    `json:"port"`
	Proto string `json:"proto"` // tcp, tcp6, udp, udp6
	Addr  string `json:"addr"`
	PID   int    `json:"pid,omitempty"`
	Cmd   string `json:"cmd,omitempty"`
	Cwd   string `json:"cwd,omitempty"`
}

// PortsResult is the prism/1 JSON payload for `prism probe ports`.
type PortsResult struct {
	Kind  string      `json:"kind"`
	Ports []PortEntry `json:"ports"`
}

func runPorts(args, fullArgs []string, stdout, stderr io.Writer) int {
	filterPort := 0
	includeUDP := false
	jsonMode := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			printHelp(stdout)
			return 0
		case a == "--json":
			jsonMode = true
		case a == "--all" || a == "--udp":
			includeUDP = true
		case (a == "--port" || a == "-p") && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n <= 0 || n > 65535 {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --port: "+args[i])
			}
			filterPort = n
		case strings.HasPrefix(a, "--port="):
			n, err := strconv.Atoi(strings.TrimPrefix(a, "--port="))
			if err != nil || n <= 0 || n > 65535 {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --port")
			}
			filterPort = n
		case strings.HasPrefix(a, "-"):
			return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "unknown flag: "+a)
		default:
			if n, err := strconv.Atoi(a); err == nil && n > 0 && n <= 65535 {
				filterPort = n
			} else {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "unexpected argument: "+a)
			}
		}
	}

	entries, err := listListeningPorts(includeUDP)
	if err != nil {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, err.Error())
	}

	if filterPort > 0 {
		var kept []PortEntry
		for _, e := range entries {
			if e.Port == filterPort {
				kept = append(kept, e)
			}
		}
		entries = kept
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Port != entries[j].Port {
			return entries[i].Port < entries[j].Port
		}
		if entries[i].Proto != entries[j].Proto {
			return entries[i].Proto < entries[j].Proto
		}
		return entries[i].PID < entries[j].PID
	})

	res := &PortsResult{Kind: "ports", Ports: entries}
	var nexts []report.Next
	for _, e := range entries {
		if strings.HasPrefix(e.Proto, "tcp") && e.Port >= 80 && e.Port != 22 && e.Port != 5432 && e.Port != 3306 && e.Port != 6379 {
			host := "127.0.0.1"
			if e.Addr != "" && e.Addr != "0.0.0.0" && e.Addr != "::" && e.Addr != "*" {
				host = e.Addr
			}
			nexts = append(nexts, report.Next{
				Cmd: fmt.Sprintf("prism probe http http://%s:%d/", host, e.Port),
				Why: fmt.Sprintf("inspect listening service on :%d (%s)", e.Port, shortCmd(e.Cmd)),
			})
			if len(nexts) >= 2 {
				break
			}
		}
	}

	if jsonMode {
		return writeEnvelope(fullArgs, res, nexts, stdout)
	}
	renderPorts(stdout, res, nexts)
	return 0
}

func shortCmd(cmd string) string {
	if cmd == "" {
		return "unknown"
	}
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return "unknown"
	}
	return fields[0]
}

func renderPorts(w io.Writer, res *PortsResult, nexts []report.Next) {
	if len(res.Ports) == 0 {
		fmt.Fprintln(w, "no listening ports found")
		return
	}
	fmt.Fprintf(w, "%d listening port(s):\n", len(res.Ports))
	fmt.Fprintf(w, "  %-6s %-5s %-15s %-7s %-36s %s\n", "PORT", "PROTO", "ADDR", "PID", "CMD", "CWD")
	for _, e := range res.Ports {
		pidStr := "-"
		if e.PID > 0 {
			pidStr = strconv.Itoa(e.PID)
		}
		cmd := e.Cmd
		if cmd == "" {
			cmd = "-"
		}
		if len(cmd) > 36 {
			cmd = cmd[:35] + "…"
		}
		cwd := e.Cwd
		if cwd == "" {
			cwd = "-"
		}
		fmt.Fprintf(w, "  %-6d %-5s %-15s %-7s %-36s %s\n", e.Port, e.Proto, e.Addr, pidStr, cmd, cwd)
	}
	if len(nexts) > 0 {
		fmt.Fprintln(w)
		for _, n := range nexts {
			fmt.Fprintf(w, "next: %-42s %s\n", n.Cmd, n.Why)
		}
	}
}
