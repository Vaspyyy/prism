package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Vaspyyy/prism/report"
)

func TestDispatchAndVersion(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "prism")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build prism: %v\n%s", err, out)
	}

	// Subcommand dispatch + version
	for _, args := range [][]string{
		{"-V"},
		{"glint", "-V"},
		{"seek", "-V"},
		{"recap", "-V"},
		{"crux", "-V"},
		{"splice", "-V"},
		{"peek", "-V"},
		{"lens", "-V"},
		{"pack", "-V"},
		{"doc", "-V"},
		{"pr", "-V"},
		{"forge", "-V"},
		{"probe", "-V"},
		{"trace", "-V"},
	} {
		out, err := exec.Command(bin, args...).CombinedOutput()
		if err != nil {
			t.Errorf("prism %v: %v\n%s", args, err, out)
		}
	}

	// install-links + argv[0] dispatch
	linkDir := t.TempDir()
	out, err := exec.Command(bin, "install-links", "--dir", linkDir).CombinedOutput()
	if err != nil {
		t.Fatalf("install-links: %v\n%s", err, out)
	}
	if out, err := exec.Command(bin, "install-links", "--dir", linkDir, "--check").CombinedOutput(); err != nil {
		t.Fatalf("install-links --check: %v\n%s", err, out)
	}
	for _, tool := range allTools {
		lp := filepath.Join(linkDir, tool.name)
		if !tool.symlink {
			if _, err := os.Lstat(lp); err == nil {
				t.Errorf("install-links should not create non-symlink subcommand %s", tool.name)
			}
			continue
		}
		got, err := exec.Command(lp, "-V").CombinedOutput()
		if err != nil || !strings.HasPrefix(string(got), tool.name+" ") {
			t.Errorf("symlink %s -V: err=%v out=%q", tool.name, err, got)
		}
	}

	// Phase 3 subcommands end-to-end smoke checks
	if docOut, err := exec.Command(bin, "doc", "strings", "Builder").CombinedOutput(); err != nil || !strings.Contains(string(docOut), "type Builder struct") {
		t.Errorf("prism doc strings Builder: err=%v out=%q", err, docOut)
	}
	if probeOut, err := exec.Command(bin, "probe", "ports", "--json").CombinedOutput(); err != nil {
		t.Errorf("prism probe ports --json: err=%v out=%q", err, probeOut)
	} else if _, err := report.Check(probeOut); err != nil {
		t.Errorf("prism probe ports --json invalid envelope: %v", err)
	}
	if traceOut, err := exec.Command(bin, "trace", "compare", "true", "true", "-n", "2", "--warmup", "0", "--json").CombinedOutput(); err != nil {
		t.Errorf("prism trace compare --json: err=%v out=%q", err, traceOut)
	} else if _, err := report.Check(traceOut); err != nil {
		t.Errorf("prism trace compare --json invalid envelope: %v", err)
	}

	// glint -A on JSON, CSV, and log files uses in-process peek card
	tmp := t.TempDir()
	jf := filepath.Join(tmp, "sample.json")
	os.WriteFile(jf, []byte(`{"users":[{"id":1,"name":"alice"},{"id":2,"name":"bob"}],"ok":true}`+"\n"), 0o644)
	got, err := exec.Command(filepath.Join(linkDir, "glint"), "--no-config", "-A", jf).CombinedOutput()
	if err != nil || !strings.Contains(string(got), ".users[]") {
		t.Errorf("glint -A sample.json expected peek schema, got err=%v:\n%s", err, got)
	}
	cf := filepath.Join(tmp, "data.csv")
	os.WriteFile(cf, []byte("id,name,score\n1,alice,95\n2,bob,88\n"), 0o644)
	gotCSV, err := exec.Command(filepath.Join(linkDir, "glint"), "--no-config", "-A", cf).CombinedOutput()
	if err != nil || !strings.Contains(string(gotCSV), "score") {
		t.Errorf("glint -A data.csv expected peek columns, got err=%v:\n%s", err, gotCSV)
	}
	lf := filepath.Join(tmp, "app.log")
	os.WriteFile(lf, []byte("2026-01-01 INFO start\n2026-01-01 ERROR failed to connect\n2026-01-01 ERROR failed to connect\n"), 0o644)
	gotLog, err := exec.Command(filepath.Join(linkDir, "glint"), "--no-config", "-A", lf).CombinedOutput()
	if err != nil || !strings.Contains(string(gotLog), "failed to connect") {
		t.Errorf("glint -A app.log expected peek error card, got err=%v:\n%s", err, gotLog)
	}

	// glint --pack works in-process
	gotPack, err := exec.Command(filepath.Join(linkDir, "glint"), "--pack", "--help").CombinedOutput()
	if err != nil || !strings.Contains(string(gotPack), "pack") {
		t.Errorf("glint --pack --help: err=%v out=%q", err, gotPack)
	}

	// prism brief text + --json
	briefOut, err := exec.Command(bin, "brief", tmp, "--no-context").CombinedOutput()
	if err != nil || !strings.Contains(string(briefOut), "next: glint -A") {
		t.Errorf("prism brief: err=%v out=%q", err, briefOut)
	}
	briefJSON, err := exec.Command(bin, "brief", tmp, "--no-context", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("prism brief --json: %v\n%s", err, briefJSON)
	}
	if _, err := report.Check(briefJSON); err != nil {
		t.Errorf("prism brief --json failed report.Check: %v\n%s", err, briefJSON)
	}

	// prism mcp JSON-RPC stdio smoke test
	mcpIn := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"prism_brief","arguments":{"dir":"` + tmp + `","no_context":true}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"peek","arguments":{"args":["-A","` + jf + `"]}}}`,
	}, "\n") + "\n"
	mcpCmd := exec.Command(bin, "mcp")
	mcpCmd.Stdin = strings.NewReader(mcpIn)
	var mcpOut bytes.Buffer
	mcpCmd.Stdout = &mcpOut
	if err := mcpCmd.Run(); err != nil {
		t.Fatalf("prism mcp: %v\n%s", err, mcpOut.String())
	}
	lines := strings.Split(strings.TrimSpace(mcpOut.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("prism mcp returned %d responses, want 4:\n%s", len(lines), mcpOut.String())
	}
	var listResp struct {
		Result struct {
			Tools []mcpToolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil || len(listResp.Result.Tools) != 13 {
		t.Errorf("tools/list got %d tools (err=%v), want 13", len(listResp.Result.Tools), err)
	}
	if !strings.Contains(lines[2], "next: glint -A") {
		t.Errorf("mcp prism_brief response unexpected: %s", lines[2])
	}
	if !strings.Contains(lines[3], ".users[]") {
		t.Errorf("mcp peek response unexpected: %s", lines[3])
	}
}
