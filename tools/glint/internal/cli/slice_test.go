package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func runSlice(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, diag bytes.Buffer
	status := run(append([]string{"--slice"}, args...), &out, &diag)
	return out.String(), diag.String(), status
}

func TestSliceQualifiedNameAndLocation(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	write(t, "a.go", "package a\n\ntype T struct{}\nfunc (t T) Do() int {\n\treturn 42\n}\nfunc Other() {}\n")
	for _, arg := range []string{"a.go:T.Do", "a.go:Do", "a.go:5", "a.go:5:2"} {
		out, diag, status := runSlice(t, "-A", arg)
		if status != 0 || diag != "" || !strings.Contains(out, "a.go:4-6 T.Do\n") ||
			!strings.Contains(out, "5 \treturn 42\n") || strings.Contains(out, "Other") {
			t.Errorf("%s: %d %q %q", arg, status, out, diag)
		}
	}
}

func TestSliceAmbiguous(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	write(t, "dup.go", "package d\nfunc init() { a() }\nfunc init() { b() }\n")
	out, diag, status := runSlice(t, "dup.go:init")
	if status != 2 || out != "" || !strings.Contains(diag, "dup.go:init#1") || !strings.Contains(diag, "dup.go:init#2") {
		t.Fatalf("ambiguous %d %q %q", status, out, diag)
	}
	out, diag, status = runSlice(t, "dup.go:init#2")
	if status != 0 || strings.Contains(out, "a()") || !strings.Contains(out, "3 func init() { b() }") {
		t.Fatalf("ordinal %d %q %q", status, out, diag)
	}
}

func TestSliceOverlapsAndBudget(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	write(t, "a.txt", "one\r\ntwo\r\nthree\r\nfour\r\nfive\r\nsix\r\nseven")
	write(t, "b.txt", "alpha\nbeta\n")
	out, diag, status := runSlice(t, "a.txt:1-4", "b.txt:1-2", "a.txt:3-7", "a.txt:3-7")
	if status != 0 || diag != "" || strings.Count(out, "3 three\n") != 1 || !strings.Contains(out, "7 seven\n") || strings.Contains(out, "\r") || strings.Count(out, "a.txt:") != 2 {
		t.Fatalf("overlap %d %q %q", status, out, diag)
	}
	out, diag, status = runSlice(t, "--budget", "4", "a.txt:4", "b.txt:1-2")
	if status != 0 || diag != "" || !strings.Contains(out, "4 four\n") || strings.Contains(out, "5 five\n") || !strings.Contains(out, "2 beta\n") || !strings.Contains(out, "partial") {
		t.Fatalf("budget %d %q %q", status, out, diag)
	}
	out, diag, status = runSlice(t, "--budget", "1", "a.txt:7", "b.txt:1-2")
	if status != 0 || diag != "" || !strings.Contains(out, "7 seven\n") || !strings.Contains(out, "refs omitted: 1") {
		t.Fatalf("omission %d %q %q", status, out, diag)
	}
}

func TestSliceErrors(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	write(t, "a.txt", "hello\n")
	write(t, "binary", "data\x00")
	write(t, "empty", "")
	write(t, "bad-utf8", "\xff")
	write(t, "too-big", strings.Repeat("x", 4<<20+1))
	for _, args := range [][]string{
		{}, {"a.txt"}, {"no.txt:1"}, {"a.txt:2"}, {"a.txt:1-3"}, {"a.txt:missing"},
		{"binary:1"}, {"bad-utf8:1"}, {"too-big:1"}, {"empty:1"}, {".:1"},
		{"--budget", "0", "a.txt:1"}, {"--copy", "a.txt:1"}, {"-M", "a.txt:1"},
		{"--changed", "a.txt:1"}, {"--since", "2h", "a.txt:1"}, {"--outline", "a.txt:1"},
		{"--ext", "go", "a.txt:1"}, {"-I", "a.txt", "a.txt:1"},
	} {
		out, diag, status := runSlice(t, args...)
		if status != 2 || diag == "" || out != "" {
			t.Errorf("%v: %d %q %q", args, status, out, diag)
		}
	}
	if err := os.Symlink("a.txt", "link.txt"); err == nil {
		out, diag, status := runSlice(t, "link.txt:1")
		if status != 2 || out != "" || !strings.Contains(diag, "regular file") {
			t.Fatalf("link %d %q %q", status, out, diag)
		}
	}
	if env, status := runJSON(t, "--no-git", "--slice", "--json", "a.txt:1"); status != 2 || env.Error == nil || env.Error.Code != "usage" {
		t.Fatalf("JSON status %d, error %+v", status, env.Error)
	}
}

func TestSliceBoundsAndUntrustedText(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	name := filepath.Join("space here", "x.txt")
	write(t, name, "line one\n\x1b[31mred\u202e"+strings.Repeat("界", 512))
	out, diag, status := runSlice(t, "--budget", strconv.Itoa(int(^uint(0)>>1)), name+":2-2")
	if status != 0 || diag != "" || !utf8.ValidString(out) || strings.ContainsAny(out, "\x1b\u202e") ||
		!strings.Contains(out, "[clipped]") || !strings.Contains(out, "red") || len(out) > 1100 {
		t.Fatalf("unsafe or clipped badly: %d %q %q", status, out, diag)
	}
}

func TestStampChecksFullSpanAfterMove(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	body := "func Value() int {\n\treturn 7\n}\n"
	write(t, "v.go", "package v\n"+body)
	out, diag, status := runSlice(t, "--stamp", "--budget", "1", "v.go:Value")
	header, _, _ := strings.Cut(out, "\n")
	fields := strings.Fields(header)
	key := fields[len(fields)-1]
	if status != 0 || diag != "" || !strings.HasPrefix(key, "v.go:Value~") || strings.Contains(out, "return 7") {
		t.Fatalf("make tag %d %q %q", status, out, diag)
	}
	write(t, "v.go", "package v\n// moved\n"+body)
	out, diag, status = runSlice(t, "--stamp", key)
	if status != 0 || diag != "" || !strings.HasPrefix(out, "unchanged v.go:3-5 ") || strings.Contains(out, "return 7") {
		t.Fatalf("moved %d %q %q", status, out, diag)
	}
	// The edit is beyond the original one-line display budget.
	write(t, "v.go", "package v\n// moved\n"+strings.Replace(body, "7", "8", 1))
	out, diag, status = runSlice(t, "--stamp", key)
	if status != 0 || diag != "" || !strings.Contains(out, " changed ") || !strings.Contains(out, "4 \treturn 8") || strings.Contains(out, key) {
		t.Fatalf("modified %d %q %q", status, out, diag)
	}
	write(t, "v.go", "package v\n")
	out, diag, status = runSlice(t, "--stamp", key)
	if status != 2 || diag == "" || out != "" {
		t.Fatalf("removed %d %q %q", status, out, diag)
	}
}

func TestStampContentAndReuse(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	write(t, "x.txt", "abc")
	out, diag, status := runSlice(t, "--stamp", "x.txt:1-1")
	const key = "x.txt:1-1~ba7816bf8f01cfea"
	if status != 0 || diag != "" || !strings.Contains(out, key) {
		t.Fatalf("digest %d %q %q", status, out, diag)
	}
	write(t, "y.txt", "uno\ndos\n")
	out, diag, status = runSlice(t, "--stamp", "--budget", "2", key, "y.txt:1-2")
	if status != 0 || diag != "" || !strings.Contains(out, "unchanged") || !strings.Contains(out, "2 dos") {
		t.Fatalf("reuse %d %q %q", status, out, diag)
	}
	write(t, "x.txt", "abc\n")
	out, diag, status = runSlice(t, "--stamp", key)
	if status != 0 || diag != "" || !strings.Contains(out, "changed x.txt:1-1~") || !strings.Contains(out, "1 abc") {
		t.Fatalf("line ending %d %q %q", status, out, diag)
	}
	if _, status := runJSON(t, "--no-git", "--stamp", "--json", "x.txt"); status != 2 {
		t.Fatal("stamp alone needs slice")
	}
}

func TestStampDoesNotEchoKnownRefs(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	write(t, "a.txt", "abc")
	const key = "a.txt:1-1~ba7816bf8f01cfea"
	out, diag, status := runSlice(t, "--stamp", "a.txt:1-1")
	if status != 0 || diag != "" || out != key+"\n1 abc\n" {
		t.Fatalf("repeated path: %d %q %q", status, out, diag)
	}
	out, diag, status = runSlice(t, "--stamp", key)
	if status != 0 || diag != "" || out != "unchanged\n" {
		t.Fatalf("unexpected echo: %d %q %q", status, out, diag)
	}
	write(t, "b.txt", "abc")
	out, diag, status = runSlice(t, "--stamp", key, "b.txt:1-1~ba7816bf8f01cfea")
	if status != 0 || diag != "" || out != "unchanged a.txt:1-1\nunchanged b.txt:1-1\n" {
		t.Fatalf("ambiguous batch: %d %q %q", status, out, diag)
	}
}

func TestSliceDeepSymbol(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	var b strings.Builder
	b.WriteString("package x\n")
	for i := 1; i <= 220; i++ {
		fmt.Fprintf(&b, "func F%d() {}\n", i)
	}
	write(t, "defs.go", b.String())
	out, diag, status := runSlice(t, "defs.go:F211")
	if status != 0 || diag != "" || !strings.Contains(out, "212 func F211() {}") || strings.Contains(out, "F210") {
		t.Fatalf("late symbol %d %q %q", status, out, diag)
	}
}
