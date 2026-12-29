package trace

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Vaspyyy/prism/report"
)

func TestTraceCompareTimingAndJSON(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := runTo([]string{"compare", "sleep 0.03", "true", "-n", "3", "--warmup", "0"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("compare failed: code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"verdict:", "faster", "MEDIAN", "PEAK RSS", "old", "new"} {
		if !strings.Contains(got, want) {
			t.Errorf("compare output missing %q:\n%s", want, got)
		}
	}

	// JSON envelope validation.
	out.Reset()
	code = runTo([]string{"compare", "sleep 0.02", "true", "-n", "2", "--warmup", "0", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("compare --json failed: code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := report.Check(out.Bytes()); err != nil {
		t.Fatalf("report.Check failed: %v\n%s", err, out.String())
	}
	var env struct {
		Result CompareResult `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Result.Speedup <= 1.0 {
		t.Errorf("expected speedup > 1.0 comparing sleep vs true, got %+v", env.Result)
	}
}

func TestProfilePathThroughRootAlias(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	file := filepath.Join(root, "render.go")
	if err := os.WriteFile(file, []byte("package render"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ root, file string }{
		{root, filepath.Join(alias, "render.go")},
		{alias, file},
	} {
		if got, ok := normalizeRepoPath(c.root, c.file); !ok || got != "render.go" {
			t.Errorf("alias lost: %q, %t", got, ok)
		}
	}
	if _, ok := normalizeRepoPath(root, filepath.Join(t.TempDir(), "other.go")); ok {
		t.Error("classified external source as a repo file")
	}
}

func TestTraceProfPprofMapsToPrismRefs(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "internal", "render")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "views.go")
	if err := os.WriteFile(srcFile, []byte(`package render

func Grid(n int) int {
	total := 0
	for i := 0; i < n; i++ {
		total += i
	}
	return total
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Synthesize a valid gzipped pprof protobuf profile pointing at internal/render/views.go:5 (inside Grid).
	profPath := filepath.Join(dir, "cpu.prof")
	if err := os.WriteFile(profPath, makeSyntheticPprof(srcFile, "render.Grid", 5, 420_000_000, 12*1024*1024), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := analyzePprofFiles([]string{profPath}, dir, false, 10)
	if err != nil {
		t.Fatalf("analyzePprofFiles failed: %v", err)
	}
	if len(res.Hotspots) != 1 {
		t.Fatalf("expected 1 hotspot, got %+v", res.Hotspots)
	}
	h := res.Hotspots[0]
	if h.Ref != "internal/render/views.go:Grid" {
		t.Errorf("expected ref internal/render/views.go:Grid, got %q", h.Ref)
	}
	if h.CPUPct != 100.0 {
		t.Errorf("expected 100%% CPU, got %.1f%%", h.CPUPct)
	}
	if h.AllocBytes != 12*1024*1024 {
		t.Errorf("expected 12MB alloc, got %d", h.AllocBytes)
	}

	// Verify CLI text + JSON rendering from repo dir.
	origWD, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	var out, errBuf bytes.Buffer
	code := runTo([]string{"prof", profPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("trace prof failed: code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"internal/render/views.go:Grid", "100.0% CPU", "12.0MB alloc", "next: seek internal/render/views.go:Grid"} {
		if !strings.Contains(got, want) {
			t.Errorf("prof output missing %q:\n%s", want, got)
		}
	}

	out.Reset()
	code = runTo([]string{"prof", "--json", profPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("trace prof --json failed: code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := report.Check(out.Bytes()); err != nil {
		t.Fatalf("report.Check failed: %v\n%s", err, out.String())
	}
}

func makeSyntheticPprof(filePath, fnName string, line int64, cpuNs, allocBytes int64) []byte {
	var msg bytes.Buffer
	putTag := func(buf *bytes.Buffer, num, wire int) {
		var tmp [10]byte
		n := binary.PutUvarint(tmp[:], uint64((num<<3)|wire))
		buf.Write(tmp[:n])
	}
	putVarint := func(buf *bytes.Buffer, num int, v uint64) {
		putTag(buf, num, 0)
		var tmp [10]byte
		n := binary.PutUvarint(tmp[:], v)
		buf.Write(tmp[:n])
	}
	putBytes := func(buf *bytes.Buffer, num int, data []byte) {
		putTag(buf, num, 2)
		var tmp [10]byte
		n := binary.PutUvarint(tmp[:], uint64(len(data)))
		buf.Write(tmp[:n])
		buf.Write(data)
	}

	// string_table: 0="", 1="cpu", 2="nanoseconds", 3="alloc_space", 4="bytes", 5=fnName, 6=filePath
	stringsTbl := []string{"", "cpu", "nanoseconds", "alloc_space", "bytes", fnName, filePath}
	for _, s := range stringsTbl {
		putBytes(&msg, 6, []byte(s))
	}
	// sample_type 0: cpu/nanoseconds
	var vt1 bytes.Buffer
	putVarint(&vt1, 1, 1)
	putVarint(&vt1, 2, 2)
	putBytes(&msg, 1, vt1.Bytes())
	// sample_type 1: alloc_space/bytes
	var vt2 bytes.Buffer
	putVarint(&vt2, 1, 3)
	putVarint(&vt2, 2, 4)
	putBytes(&msg, 1, vt2.Bytes())

	// function id=1
	var fn bytes.Buffer
	putVarint(&fn, 1, 1)
	putVarint(&fn, 2, 5)
	putVarint(&fn, 4, 6)
	putVarint(&fn, 5, uint64(line))
	putBytes(&msg, 5, fn.Bytes())

	// location id=1 -> line(fn=1, line=line)
	var ln bytes.Buffer
	putVarint(&ln, 1, 1)
	putVarint(&ln, 2, uint64(line))
	var loc bytes.Buffer
	putVarint(&loc, 1, 1)
	putBytes(&loc, 4, ln.Bytes())
	putBytes(&msg, 4, loc.Bytes())

	// sample -> location_id=1, values=[cpuNs, allocBytes]
	var smp bytes.Buffer
	putVarint(&smp, 1, 1)
	putVarint(&smp, 2, uint64(cpuNs))
	putVarint(&smp, 2, uint64(allocBytes))
	putBytes(&msg, 2, smp.Bytes())

	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write(msg.Bytes())
	_ = gz.Close()
	return gzBuf.Bytes()
}
