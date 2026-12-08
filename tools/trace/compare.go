package trace

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/report"
)

// BenchStats summarizes timing and memory across N runs of one command.
type BenchStats struct {
	Cmd          string  `json:"cmd"`
	Runs         int     `json:"runs"`
	MinMS        float64 `json:"min_ms"`
	MedianMS     float64 `json:"median_ms"`
	MeanMS       float64 `json:"mean_ms"`
	P95MS        float64 `json:"p95_ms"`
	CPUMS        float64 `json:"cpu_ms"`
	PeakRSSBytes int64   `json:"peak_rss_bytes,omitempty"`
	Instructions int64   `json:"instructions,omitempty"`
	Cycles       int64   `json:"cycles,omitempty"`
}

// SyscallDiff compares counts of one syscall between old and new.
type SyscallDiff struct {
	Name   string `json:"name"`
	OldCnt int64  `json:"old_calls"`
	NewCnt int64  `json:"new_calls"`
	Delta  int64  `json:"delta"`
	OldPct string `json:"old_time_pct,omitempty"`
	NewPct string `json:"new_time_pct,omitempty"`
}

// CompareResult is the prism/1 JSON payload for `prism trace compare`.
type CompareResult struct {
	Kind        string        `json:"kind"`
	LoadStatus  string        `json:"load_status,omitempty"`
	LoadBusy    bool          `json:"load_busy,omitempty"`
	Old         BenchStats    `json:"old"`
	New         BenchStats    `json:"new"`
	Speedup     float64       `json:"speedup"`   // old_median / new_median (>1 means new is faster)
	DeltaPct    float64       `json:"delta_pct"` // (new - old) / old * 100 (negative means faster)
	RSSDeltaPct float64       `json:"rss_delta_pct,omitempty"`
	Syscalls    []SyscallDiff `json:"syscalls,omitempty"`
}

type sampleRun struct {
	wall   time.Duration
	cpu    time.Duration
	maxRSS int64
}

func runCompare(args, fullArgs []string, stdout, stderr io.Writer) int {
	runs := 7
	warmup := 1
	wantStrace := false
	wantPerf := false
	strictLoad := false
	jsonMode := false
	var pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			printHelp(stdout)
			return 0
		case a == "--json":
			jsonMode = true
		case a == "--strace":
			wantStrace = true
		case a == "--perf":
			wantPerf = true
		case a == "--strict-load":
			strictLoad = true
		case (a == "-n" || a == "--runs") && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --runs: "+args[i])
			}
			runs = n
		case a == "--warmup" && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --warmup: "+args[i])
			}
			warmup = n
		case strings.HasPrefix(a, "-"):
			return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "unknown flag: "+a)
		default:
			pos = append(pos, a)
		}
	}

	if len(pos) != 2 {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, `usage: prism trace compare "<old>" "<new>" [-n 7] [--strace] [--perf]`)
	}
	oldCmd, newCmd := pos[0], pos[1]

	loadStatus, busy := checkHostLoad()
	if busy && strictLoad {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, "host is busy ("+loadStatus+"); re-run without --strict-load to measure anyway")
	}

	// Warmup both commands.
	for i := 0; i < warmup; i++ {
		if _, err := runShellOnce(oldCmd); err != nil {
			return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, "old command failed during warmup: "+err.Error())
		}
		if _, err := runShellOnce(newCmd); err != nil {
			return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, "new command failed during warmup: "+err.Error())
		}
	}

	// Interleaved runs so background jitter cancels out.
	oldSamples := make([]sampleRun, 0, runs)
	newSamples := make([]sampleRun, 0, runs)
	for i := 0; i < runs; i++ {
		if i%2 == 0 {
			s1, err := runShellOnce(oldCmd)
			if err != nil {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, "old command failed: "+err.Error())
			}
			oldSamples = append(oldSamples, s1)
			s2, err := runShellOnce(newCmd)
			if err != nil {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, "new command failed: "+err.Error())
			}
			newSamples = append(newSamples, s2)
		} else {
			s2, err := runShellOnce(newCmd)
			if err != nil {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, "new command failed: "+err.Error())
			}
			newSamples = append(newSamples, s2)
			s1, err := runShellOnce(oldCmd)
			if err != nil {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, "old command failed: "+err.Error())
			}
			oldSamples = append(oldSamples, s1)
		}
	}

	oldStats := summarizeSamples(oldCmd, oldSamples)
	newStats := summarizeSamples(newCmd, newSamples)

	if wantPerf {
		oldStats.Instructions, oldStats.Cycles = capturePerfStat(oldCmd)
		newStats.Instructions, newStats.Cycles = capturePerfStat(newCmd)
	}

	var sysDiffs []SyscallDiff
	if wantStrace {
		sysDiffs = captureStraceDiff(oldCmd, newCmd)
	}

	var speedup, deltaPct, rssDeltaPct float64
	if newStats.MedianMS > 0 {
		speedup = oldStats.MedianMS / newStats.MedianMS
	}
	if oldStats.MedianMS > 0 {
		deltaPct = (newStats.MedianMS - oldStats.MedianMS) / oldStats.MedianMS * 100.0
	}
	if oldStats.PeakRSSBytes > 0 && newStats.PeakRSSBytes > 0 {
		rssDeltaPct = float64(newStats.PeakRSSBytes-oldStats.PeakRSSBytes) / float64(oldStats.PeakRSSBytes) * 100.0
	}

	res := &CompareResult{
		Kind:        "compare",
		LoadStatus:  loadStatus,
		LoadBusy:    busy,
		Old:         oldStats,
		New:         newStats,
		Speedup:     math.Round(speedup*100) / 100,
		DeltaPct:    math.Round(deltaPct*10) / 10,
		RSSDeltaPct: math.Round(rssDeltaPct*10) / 10,
		Syscalls:    sysDiffs,
	}

	if jsonMode {
		return writeEnvelope(fullArgs, res, nil, stdout)
	}
	renderCompare(stdout, res)
	return 0
}

func checkHostLoad() (status string, busy bool) {
	if pulseBin, err := exec.LookPath("pulse"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, pulseBin, "load").CombinedOutput()
		if err == nil {
			line := strings.TrimSpace(string(out))
			if nl := strings.IndexByte(line, '\n'); nl >= 0 {
				line = strings.TrimSpace(line[:nl])
			}
			if line != "" {
				return line, strings.HasPrefix(strings.ToLower(line), "busy")
			}
		}
	}
	// Fallback: /proc/loadavg on Linux.
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) > 0 {
			load1, _ := strconv.ParseFloat(fields[0], 64)
			cpus := float64(runtime.NumCPU())
			if cpus < 1 {
				cpus = 1
			}
			isBusy := load1 > cpus*0.7
			tag := "quiet"
			if isBusy {
				tag = "busy"
			}
			return fmt.Sprintf("%s: load1=%.2f (%.0f cores)", tag, load1, cpus), isBusy
		}
	}
	return "unknown", false
}

func runShellOnce(command string) (sampleRun, error) {
	shell := "/bin/sh"
	if runtime.GOOS == "windows" {
		shell = "cmd"
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command(shell, "/C", command)
	} else {
		cmd = exec.Command(shell, "-c", command)
	}
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	t0 := time.Now()
	err := cmd.Run()
	wall := time.Since(t0)
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return sampleRun{}, fmt.Errorf("%v (%s)", err, firstLine(msg))
		}
		return sampleRun{}, err
	}
	userDur, sysDur, maxRSS := extractRusage(cmd.ProcessState)
	return sampleRun{
		wall:   wall,
		cpu:    userDur + sysDur,
		maxRSS: maxRSS,
	}, nil
}

func summarizeSamples(cmd string, samples []sampleRun) BenchStats {
	n := len(samples)
	walls := make([]float64, n)
	cpus := make([]float64, n)
	var sumWall float64
	var peakRSS int64
	for i, s := range samples {
		w := float64(s.wall.Microseconds()) / 1000.0
		c := float64(s.cpu.Microseconds()) / 1000.0
		walls[i] = w
		cpus[i] = c
		sumWall += w
		if s.maxRSS > peakRSS {
			peakRSS = s.maxRSS
		}
	}
	sort.Float64s(walls)
	sort.Float64s(cpus)
	return BenchStats{
		Cmd:          cmd,
		Runs:         n,
		MinMS:        round2(walls[0]),
		MedianMS:     round2(percentile(walls, 0.50)),
		MeanMS:       round2(sumWall / float64(n)),
		P95MS:        round2(percentile(walls, 0.95)),
		CPUMS:        round2(percentile(cpus, 0.50)),
		PeakRSSBytes: peakRSS,
	}
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func capturePerfStat(command string) (instructions, cycles int64) {
	perfBin, err := exec.LookPath("perf")
	if err != nil {
		return 0, 0
	}
	cmd := exec.Command(perfBin, "stat", "-x,", "-e", "instructions,cycles", "--", "/bin/sh", "-c", command)
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 3 {
			continue
		}
		val, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		if err != nil {
			continue
		}
		ev := strings.ToLower(strings.TrimSpace(parts[2]))
		if strings.HasPrefix(ev, "instructions") {
			instructions = val
		} else if strings.HasPrefix(ev, "cycles") {
			cycles = val
		}
	}
	return instructions, cycles
}

type syscallRow struct {
	calls int64
	pct   string
}

func captureStraceDiff(oldCmd, newCmd string) []SyscallDiff {
	straceBin, err := exec.LookPath("strace")
	if err != nil {
		return nil
	}
	oldMap := parseStraceSummary(straceBin, oldCmd)
	newMap := parseStraceSummary(straceBin, newCmd)
	if len(oldMap) == 0 && len(newMap) == 0 {
		return nil
	}
	names := make(map[string]bool)
	for k := range oldMap {
		names[k] = true
	}
	for k := range newMap {
		names[k] = true
	}
	var diffs []SyscallDiff
	for name := range names {
		o, n := oldMap[name], newMap[name]
		delta := n.calls - o.calls
		if delta == 0 && o.calls < 10 {
			continue
		}
		diffs = append(diffs, SyscallDiff{
			Name:   name,
			OldCnt: o.calls,
			NewCnt: n.calls,
			Delta:  delta,
			OldPct: o.pct,
			NewPct: n.pct,
		})
	}
	sort.Slice(diffs, func(i, j int) bool {
		ai, aj := abs64(diffs[i].Delta), abs64(diffs[j].Delta)
		if ai != aj {
			return ai > aj
		}
		return diffs[i].OldCnt+diffs[i].NewCnt > diffs[j].OldCnt+diffs[j].NewCnt
	})
	if len(diffs) > 8 {
		diffs = diffs[:8]
	}
	return diffs
}

func parseStraceSummary(straceBin, command string) map[string]syscallRow {
	cmd := exec.Command(straceBin, "-c", "-f", "/bin/sh", "-c", command)
	var stderr bytes.Buffer
	cmd.Stdout = io.Discard
	cmd.Stderr = &stderr
	_ = cmd.Run()
	out := make(map[string]syscallRow)
	inTable := false
	for _, line := range strings.Split(stderr.String(), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "------") {
			inTable = !inTable
			continue
		}
		if !inTable || t == "" {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) < 5 {
			continue
		}
		name := fields[len(fields)-1]
		if name == "total" {
			continue
		}
		calls, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			continue
		}
		out[name] = syscallRow{calls: calls, pct: fields[0] + "%"}
	}
	return out
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func renderCompare(w io.Writer, res *CompareResult) {
	if res.LoadStatus != "" {
		prefix := "load: "
		if res.LoadBusy {
			prefix = "warning (host busy): "
		}
		fmt.Fprintf(w, "%s%s\n", prefix, res.LoadStatus)
	}

	verdict := "same"
	if res.Speedup >= 1.03 {
		verdict = fmt.Sprintf("%.2fx faster (%+.1f%%)", res.Speedup, res.DeltaPct)
	} else if res.Speedup > 0 && res.Speedup <= 0.97 {
		verdict = fmt.Sprintf("%.2fx slower (%+.1f%%)", 1.0/res.Speedup, res.DeltaPct)
	}
	fmt.Fprintf(w, "verdict: %s  (%d interleaved runs)\n\n", verdict, res.Old.Runs)

	fmt.Fprintf(w, "  %-6s  %9s  %9s  %9s  %9s  %9s  %s\n", "TARGET", "MEDIAN", "MIN", "P95", "CPU", "PEAK RSS", "COMMAND")
	fmt.Fprintf(w, "  %-6s  %7.2fms  %7.2fms  %7.2fms  %7.2fms  %9s  %s\n",
		"old", res.Old.MedianMS, res.Old.MinMS, res.Old.P95MS, res.Old.CPUMS, formatBytes(res.Old.PeakRSSBytes), clipCmd(res.Old.Cmd, 48))
	fmt.Fprintf(w, "  %-6s  %7.2fms  %7.2fms  %7.2fms  %7.2fms  %9s  %s\n",
		"new", res.New.MedianMS, res.New.MinMS, res.New.P95MS, res.New.CPUMS, formatBytes(res.New.PeakRSSBytes), clipCmd(res.New.Cmd, 48))

	if res.Old.Instructions > 0 && res.New.Instructions > 0 {
		insPct := float64(res.New.Instructions-res.Old.Instructions) / float64(res.Old.Instructions) * 100.0
		fmt.Fprintf(w, "\n  instructions: %s -> %s (%+.1f%%)\n",
			formatCount(res.Old.Instructions), formatCount(res.New.Instructions), insPct)
	}

	if len(res.Syscalls) > 0 {
		fmt.Fprintf(w, "\nsyscall diff (strace -c, top %d):\n", len(res.Syscalls))
		fmt.Fprintf(w, "  %-18s  %8s  %8s  %9s\n", "SYSCALL", "OLD", "NEW", "DELTA")
		for _, sc := range res.Syscalls {
			fmt.Fprintf(w, "  %-18s  %8d  %8d  %+9d\n", sc.Name, sc.OldCnt, sc.NewCnt, sc.Delta)
		}
	}
}

func formatBytes(b int64) string {
	if b <= 0 {
		return "-"
	}
	switch {
	case b < 1024:
		return fmt.Sprintf("%dB", b)
	case b < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(b)/1024)
	case b < 1024*1024*1024:
		return fmt.Sprintf("%.1fMB", float64(b)/(1024*1024))
	default:
		return fmt.Sprintf("%.2fGB", float64(b)/(1024*1024*1024))
	}
}

func formatCount(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func clipCmd(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return s[:idx]
	}
	return s
}
