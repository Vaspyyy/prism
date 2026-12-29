package trace

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Vaspyyy/prism/outline"
	"github.com/Vaspyyy/prism/ref"
	"github.com/Vaspyyy/prism/repo"
	"github.com/Vaspyyy/prism/report"
)

// Hotspot is one profiled symbol mapped to a Prism ref (when inside the repo).
type Hotspot struct {
	Ref          string  `json:"ref,omitempty"`
	Symbol       string  `json:"symbol"`
	File         string  `json:"file,omitempty"`
	Line         int     `json:"line,omitempty"`
	InRepo       bool    `json:"in_repo"`
	CPUPct       float64 `json:"cpu_pct,omitempty"`
	CPUFlatMS    float64 `json:"cpu_flat_ms,omitempty"`
	CPUCumPct    float64 `json:"cpu_cum_pct,omitempty"`
	AllocBytes   int64   `json:"alloc_bytes,omitempty"`
	AllocPct     float64 `json:"alloc_pct,omitempty"`
	AllocObjects int64   `json:"alloc_objects,omitempty"`
}

// ProfResult is the prism/1 JSON payload for `prism trace prof`.
type ProfResult struct {
	Kind            string    `json:"kind"`
	Backend         string    `json:"backend"` // pprof, perf
	Command         string    `json:"command,omitempty"`
	TotalCPUMS      float64   `json:"total_cpu_ms,omitempty"`
	TotalAllocBytes int64     `json:"total_alloc_bytes,omitempty"`
	Hotspots        []Hotspot `json:"hotspots"`
}

func runProf(args, fullArgs []string, stdout, stderr io.Writer) int {
	topN := 10
	includeAll := false
	jsonMode := false
	var cmdArgs []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(cmdArgs) == 0 {
			switch {
			case a == "-h" || a == "--help":
				printHelp(stdout)
				return 0
			case a == "--json":
				jsonMode = true
				continue
			case a == "--all" || a == "-a":
				includeAll = true
				continue
			case (a == "--top" || a == "-n") && i+1 < len(args):
				i++
				n, err := strconv.Atoi(args[i])
				if err != nil || n < 1 {
					return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --top: "+args[i])
				}
				topN = n
				continue
			case a == "--":
				cmdArgs = append(cmdArgs, args[i+1:]...)
				i = len(args)
				continue
			case strings.HasPrefix(a, "-"):
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "unknown flag: "+a)
			}
		}
		cmdArgs = append(cmdArgs, a)
	}

	if len(cmdArgs) == 0 {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "usage: prism trace prof <go test ... | file.prof | cmd ...>")
	}

	cwd, _ := os.Getwd()
	info, _ := repo.Detect(cwd)
	rootDir := cwd
	if info != nil && info.Root != "" {
		rootDir = info.Root
	}

	var (
		res *ProfResult
		err error
	)

	// Mode 1: Existing .prof / .pprof file(s).
	if isPprofFileArg(cmdArgs[0]) {
		res, err = analyzePprofFiles(cmdArgs, rootDir, includeAll, topN)
	} else if len(cmdArgs) >= 2 && cmdArgs[0] == "go" && cmdArgs[1] == "test" {
		// Mode 2: Go test/benchmark command -> auto-inject -cpuprofile & -memprofile.
		res, err = profileGoTest(cmdArgs, cwd, rootDir, includeAll, topN)
	} else {
		// Mode 3: Native perf record/report for arbitrary binaries.
		res, err = profilePerf(cmdArgs, cwd, rootDir, includeAll, topN)
	}
	if err != nil {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, err.Error())
	}

	var nexts []report.Next
	seen := make(map[string]bool)
	for _, h := range res.Hotspots {
		if h.InRepo && h.Ref != "" && !seen[h.Ref] {
			seen[h.Ref] = true
			why := formatHotspotMetrics(h)
			nexts = append(nexts, report.Next{Cmd: "seek " + h.Ref, Why: why})
			if len(nexts) >= 3 {
				break
			}
		}
	}

	if jsonMode {
		return writeEnvelope(fullArgs, res, nexts, stdout)
	}
	renderProf(stdout, res, nexts)
	return 0
}

func isPprofFileArg(arg string) bool {
	low := strings.ToLower(arg)
	if strings.HasSuffix(low, ".prof") || strings.HasSuffix(low, ".pprof") || strings.HasSuffix(low, ".pb.gz") {
		if fi, err := os.Stat(arg); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

func profileGoTest(cmdArgs []string, cwd, rootDir string, includeAll bool, topN int) (*ProfResult, error) {
	tmpDir, err := os.MkdirTemp("", "prism-trace-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	cpuPath := filepath.Join(tmpDir, "cpu.prof")
	memPath := filepath.Join(tmpDir, "mem.prof")

	// Inject -cpuprofile and -memprofile right after `go test`.
	runArgs := []string{"test", "-cpuprofile=" + cpuPath, "-memprofile=" + memPath}
	runArgs = append(runArgs, cmdArgs[2:]...)

	cmd := exec.Command("go", runArgs...)
	cmd.Dir = cwd
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go test failed: %v\n%s", err, tailLines(out.String(), 10))
	}

	var profFiles []string
	if fi, err := os.Stat(cpuPath); err == nil && fi.Size() > 0 {
		profFiles = append(profFiles, cpuPath)
	}
	if fi, err := os.Stat(memPath); err == nil && fi.Size() > 0 {
		profFiles = append(profFiles, memPath)
	}
	if len(profFiles) == 0 {
		return nil, fmt.Errorf("go test produced no CPU or memory profiles")
	}

	res, err := analyzePprofFiles(profFiles, rootDir, includeAll, topN)
	if err != nil {
		return nil, err
	}
	res.Command = strings.Join(cmdArgs, " ")
	return res, nil
}

func analyzePprofFiles(paths []string, rootDir string, includeAll bool, topN int) (*ProfResult, error) {
	type agg struct {
		symbol   string
		file     string
		line     int
		ref      string
		inRepo   bool
		cpuFlat  int64 // nanoseconds
		cpuCum   int64
		allocB   int64 // bytes
		allocObj int64
	}
	byKey := make(map[string]*agg)
	var totalCPUNs int64
	var totalAllocB int64

	outlineCache := make(map[string][]outline.Symbol)
	type sourcePath struct {
		path  string
		local bool
	}
	sources := make(map[string]sourcePath)
	getOrCreate := func(fnName, fileName string, line int) *agg {
		src, known := sources[fileName]
		if !known {
			src.path, src.local = normalizeRepoPath(rootDir, fileName)
			sources[fileName] = src
		}
		relPath, inRepo := src.path, src.local
		prismRef := ""
		if inRepo {
			prismRef = resolveRefCached(rootDir, relPath, line, outlineCache)
		}
		key := prismRef
		if key == "" {
			key = fnName
		}
		a := byKey[key]
		if a == nil {
			a = &agg{
				symbol: fnName,
				file:   relPath,
				line:   line,
				ref:    prismRef,
				inRepo: inRepo,
			}
			byKey[key] = a
		}
		return a
	}

	for _, path := range paths {
		p, err := readPprofFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		cpuIdx := findSampleTypeIdx(p.SampleTypes, "cpu", "nanoseconds")
		if cpuIdx < 0 {
			cpuIdx = findSampleTypeIdx(p.SampleTypes, "samples", "")
		}
		allocSpaceIdx := findSampleTypeIdx(p.SampleTypes, "alloc_space", "")
		if allocSpaceIdx < 0 {
			allocSpaceIdx = findSampleTypeIdx(p.SampleTypes, "inuse_space", "")
		}
		allocObjIdx := findSampleTypeIdx(p.SampleTypes, "alloc_objects", "")

		for _, s := range p.Samples {
			if len(s.LocationIDs) == 0 {
				continue
			}
			var cpuVal, allocVal, objVal int64
			if cpuIdx >= 0 && cpuIdx < len(s.Values) {
				cpuVal = s.Values[cpuIdx]
				totalCPUNs += cpuVal
			}
			if allocSpaceIdx >= 0 && allocSpaceIdx < len(s.Values) {
				allocVal = s.Values[allocSpaceIdx]
				totalAllocB += allocVal
			}
			if allocObjIdx >= 0 && allocObjIdx < len(s.Values) {
				objVal = s.Values[allocObjIdx]
			}

			// Leaf frame (flat CPU + alloc attribution).
			seenCum := make(map[string]bool)
			for i, locID := range s.LocationIDs {
				loc, ok := p.Locations[locID]
				if !ok || len(loc.Lines) == 0 {
					continue
				}
				ln := loc.Lines[0]
				fn := p.Functions[ln.FunctionID]
				fnName := p.str(fn.NameIdx)
				if fnName == "" {
					fnName = p.str(fn.SysNameIdx)
				}
				fileName := p.str(fn.FileIdx)
				lineNo := int(ln.Line)
				if lineNo <= 0 {
					lineNo = int(fn.StartLine)
				}
				a := getOrCreate(fnName, fileName, lineNo)
				if i == 0 {
					a.cpuFlat += cpuVal
					a.allocB += allocVal
					a.allocObj += objVal
				}
				cumKey := a.ref
				if cumKey == "" {
					cumKey = a.symbol
				}
				if !seenCum[cumKey] {
					seenCum[cumKey] = true
					a.cpuCum += cpuVal
				}
			}
		}
	}

	var all []*agg
	var repoOnly []*agg
	for _, a := range byKey {
		if a.cpuFlat == 0 && a.cpuCum == 0 && a.allocB == 0 {
			continue
		}
		all = append(all, a)
		if a.inRepo {
			repoOnly = append(repoOnly, a)
		}
	}

	// Default to repo frames when available (unless --all); fallback to all frames if none are in-repo.
	list := repoOnly
	if includeAll || len(list) == 0 {
		list = all
	}

	sort.Slice(list, func(i, j int) bool {
		si := scoreAgg(list[i].cpuFlat, list[i].cpuCum, totalCPUNs, list[i].allocB, totalAllocB)
		sj := scoreAgg(list[j].cpuFlat, list[j].cpuCum, totalCPUNs, list[j].allocB, totalAllocB)
		if si != sj {
			return si > sj
		}
		return list[i].symbol < list[j].symbol
	})

	if topN > 0 && len(list) > topN {
		list = list[:topN]
	}

	hotspots := make([]Hotspot, 0, len(list))
	for _, a := range list {
		var cpuPct, cpuCumPct, allocPct float64
		if totalCPUNs > 0 {
			cpuPct = round1(float64(a.cpuFlat) / float64(totalCPUNs) * 100.0)
			cpuCumPct = round1(float64(a.cpuCum) / float64(totalCPUNs) * 100.0)
		}
		if totalAllocB > 0 {
			allocPct = round1(float64(a.allocB) / float64(totalAllocB) * 100.0)
		}
		hotspots = append(hotspots, Hotspot{
			Ref:          a.ref,
			Symbol:       a.symbol,
			File:         a.file,
			Line:         a.line,
			InRepo:       a.inRepo,
			CPUPct:       cpuPct,
			CPUFlatMS:    round2(float64(a.cpuFlat) / 1e6),
			CPUCumPct:    cpuCumPct,
			AllocBytes:   a.allocB,
			AllocPct:     allocPct,
			AllocObjects: a.allocObj,
		})
	}

	return &ProfResult{
		Kind:            "prof",
		Backend:         "pprof",
		TotalCPUMS:      round2(float64(totalCPUNs) / 1e6),
		TotalAllocBytes: totalAllocB,
		Hotspots:        hotspots,
	}, nil
}

func scoreAgg(cpuFlat, cpuCum, totalCPU, allocB, totalAlloc int64) float64 {
	var s float64
	if totalCPU > 0 {
		s += float64(cpuFlat)/float64(totalCPU)*100.0 + float64(cpuCum)/float64(totalCPU)*25.0
	}
	if totalAlloc > 0 {
		s += float64(allocB) / float64(totalAlloc) * 80.0
	}
	return s
}

func findSampleTypeIdx(types []pprofValueType, wantType, wantUnit string) int {
	for i, vt := range types {
		if vt.Type == wantType && (wantUnit == "" || vt.Unit == wantUnit) {
			return i
		}
	}
	return -1
}

var rePerfReportLine = regexp.MustCompile(`^\s*(\d+\.\d+)%\s+\S+\s+\S+\s+\[.\]\s+(.+?)\s*$`)

func profilePerf(cmdArgs []string, cwd, rootDir string, includeAll bool, topN int) (*ProfResult, error) {
	perfBin, err := exec.LookPath("perf")
	if err != nil {
		return nil, fmt.Errorf("perf not found on PATH (pass a `go test ...` command or `.prof` file, or install linux perf)")
	}
	tmpDir, err := os.MkdirTemp("", "prism-perf-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	perfData := filepath.Join(tmpDir, "perf.data")

	recArgs := append([]string{"record", "-F", "99", "-o", perfData, "--"}, cmdArgs...)
	rec := exec.Command(perfBin, recArgs...)
	rec.Dir = cwd
	var recErr bytes.Buffer
	rec.Stdout = io.Discard
	rec.Stderr = &recErr
	if err := rec.Run(); err != nil {
		msg := strings.TrimSpace(recErr.String())
		if strings.Contains(msg, "perf_event_paranoid") {
			return nil, fmt.Errorf("perf blocked by kernel perf_event_paranoid (run `sudo sysctl kernel.perf_event_paranoid=1` or profile with `go test`)")
		}
		return nil, fmt.Errorf("perf record failed: %v (%s)", err, firstLine(msg))
	}

	rep := exec.Command(perfBin, "report", "--stdio", "-i", perfData, "--no-children", "--percent-limit", "0.5")
	rep.Dir = cwd
	raw, err := rep.Output()
	if err != nil {
		return nil, fmt.Errorf("perf report failed: %w", err)
	}

	var hotspots []Hotspot
	for _, line := range strings.Split(string(raw), "\n") {
		m := rePerfReportLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		pct, _ := strconv.ParseFloat(m[1], 64)
		sym := strings.TrimSpace(m[2])
		if !includeAll && (strings.HasPrefix(sym, "0x") || strings.HasPrefix(sym, "[")) {
			continue
		}
		hotspots = append(hotspots, Hotspot{
			Symbol: sym,
			CPUPct: round1(pct),
		})
		if topN > 0 && len(hotspots) >= topN {
			break
		}
	}

	return &ProfResult{
		Kind:     "prof",
		Backend:  "perf",
		Command:  strings.Join(cmdArgs, " "),
		Hotspots: hotspots,
	}, nil
}

func normalizeRepoPath(rootDir, fileName string) (string, bool) {
	if fileName == "" {
		return "", false
	}
	cleanFile := filepath.Clean(fileName)
	cleanRoot := filepath.Clean(rootDir)
	if rel, err := filepath.Rel(cleanRoot, cleanFile); err == nil && filepath.IsLocal(rel) {
		return filepath.ToSlash(rel), true
	}
	// Profiles and the working directory can spell the same root differently
	// (notably /var vs /private/var on macOS). Only remap real, local files.
	if filepath.IsAbs(cleanRoot) && filepath.IsAbs(cleanFile) {
		if realFile, err := filepath.EvalSymlinks(cleanFile); err == nil {
			if realRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
				if rel, err := filepath.Rel(realRoot, realFile); err == nil && filepath.IsLocal(rel) {
					return filepath.ToSlash(rel), true
				}
			}
		}
	}
	return filepath.ToSlash(cleanFile), false
}

func resolveRefCached(rootDir, relPath string, line int, cache map[string][]outline.Symbol) string {
	syms, ok := cache[relPath]
	if !ok {
		full := filepath.Join(rootDir, filepath.FromSlash(relPath))
		if data, rok := outline.Read(full); rok {
			syms = outline.Parse(relPath, data, 10000)
		}
		cache[relPath] = syms
	}
	if len(syms) == 0 {
		if line > 0 {
			return fmt.Sprintf("%s:%d", relPath, line)
		}
		return relPath
	}
	targets := ref.Targets(relPath, syms)
	refs := ref.Refs(targets)
	bestIdx := -1
	bestSpan := 1 << 30
	for i, s := range syms {
		end := s.End
		if end < s.Line {
			end = s.Line
		}
		if line >= s.Line && line <= end {
			if span := end - s.Line; span < bestSpan {
				bestSpan = span
				bestIdx = i
			}
		}
	}
	if bestIdx >= 0 {
		return refs[bestIdx].String()
	}
	if line > 0 {
		return fmt.Sprintf("%s:%d", relPath, line)
	}
	return relPath
}

func renderProf(w io.Writer, res *ProfResult, nexts []report.Next) {
	header := fmt.Sprintf("profile (%s)", res.Backend)
	if res.Command != "" {
		header += " — " + res.Command
	}
	fmt.Fprintln(w, header)
	var totals []string
	if res.TotalCPUMS > 0 {
		totals = append(totals, fmt.Sprintf("CPU %.1fms", res.TotalCPUMS))
	}
	if res.TotalAllocBytes > 0 {
		totals = append(totals, fmt.Sprintf("alloc %s", formatBytes(res.TotalAllocBytes)))
	}
	if len(totals) > 0 {
		fmt.Fprintf(w, "  totals: %s\n", strings.Join(totals, " · "))
	}

	if len(res.Hotspots) == 0 {
		fmt.Fprintln(w, "\n(no profile samples recorded; try a longer benchmark or --all)")
		return
	}

	fmt.Fprintf(w, "\ntop %d hotspots:\n", len(res.Hotspots))
	for _, h := range res.Hotspots {
		label := h.Ref
		if label == "" {
			label = h.Symbol
		}
		fmt.Fprintf(w, "  %-46s %s\n", label, formatHotspotMetrics(h))
	}

	if len(nexts) > 0 {
		fmt.Fprintln(w)
		for _, n := range nexts {
			fmt.Fprintf(w, "next: %-42s %s\n", n.Cmd, n.Why)
		}
	}
}

func formatHotspotMetrics(h Hotspot) string {
	var parts []string
	if h.CPUPct > 0 || h.CPUCumPct > 0 {
		if h.CPUPct > 0 {
			parts = append(parts, fmt.Sprintf("%.1f%% CPU", h.CPUPct))
		} else {
			parts = append(parts, fmt.Sprintf("%.1f%% cum CPU", h.CPUCumPct))
		}
	}
	if h.AllocBytes > 0 {
		parts = append(parts, fmt.Sprintf("%s alloc (%.1f%%)", formatBytes(h.AllocBytes), h.AllocPct))
	}
	if len(parts) == 0 {
		return "sampled"
	}
	return strings.Join(parts, ", ")
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func tailLines(s string, max int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) <= max {
		return strings.TrimSpace(s)
	}
	return strings.Join(lines[len(lines)-max:], "\n")
}
