package doc

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Vaspyyy/prism/report"
)

func TestResolveGoModCacheAndReplaceAndStdlib(t *testing.T) {
	tmp := t.TempDir()
	modCache := filepath.Join(tmp, "modcache")
	proj := filepath.Join(tmp, "proj")
	t.Setenv("GOMODCACHE", modCache)

	// Fake cached module with uppercase letters (tests !escaping).
	cachedPkg := filepath.Join(modCache, "github.com", "!acme", "widget@v1.2.3", "sub")
	if err := os.MkdirAll(cachedPkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cachedPkg, "widget.go"), []byte(`// Package sub builds widgets.
package sub

// Client talks to widgets.
type Client struct {
	Endpoint string
	secret   string
}

// NewClient constructs a Client.
func NewClient(endpoint string) *Client { return &Client{Endpoint: endpoint} }

// Fetch loads a widget by ID.
func (c *Client) Fetch(id int) (string, error) { return "", nil }

func hiddenHelper() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte(`module example.com/app

go 1.24

require (
	github.com/Acme/widget v1.2.3
)
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := runTo([]string{"--dir", proj, "github.com/Acme/widget/sub"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"v1.2.3 (go)", "NewClient", "func (c *Client) Fetch", "Package sub builds widgets"} {
		if !strings.Contains(got, want) {
			t.Errorf("overview missing %q:\n%s", want, got)
		}
	}
	// Method detail query (`Client.Fetch`).
	out.Reset()
	code = runTo([]string{"--dir", proj, "github.com/Acme/widget/sub", "Client.Fetch"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "Fetch loads a widget by ID") {
		t.Fatalf("method lookup failed: code=%d out=%s stderr=%s", code, out.String(), errBuf.String())
	}
	if strings.Contains(got, "hiddenHelper") {
		t.Errorf("overview leaked unexported symbol:\n%s", got)
	}

	// Symbol detail query + JSON envelope check.
	out.Reset()
	code = runTo([]string{"--dir", proj, "--json", "github.com/Acme/widget/sub", "Client"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("json code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := report.Check(out.Bytes()); err != nil {
		t.Fatalf("report.Check failed: %v\n%s", err, out.String())
	}
	var env struct {
		Result Result `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Result.Match == nil || env.Result.Match.Name != "Client" {
		t.Fatalf("expected Match=Client, got %+v", env.Result.Match)
	}
	if len(env.Result.Match.Members) < 2 {
		t.Fatalf("expected struct field + method members, got %+v", env.Result.Match.Members)
	}

	// Go stdlib fallback (`strings`).
	out.Reset()
	code = runTo([]string{"--dir", proj, "strings", "Builder"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("stdlib strings Builder failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "type Builder struct") {
		t.Errorf("expected stdlib Builder doc, got:\n%s", out.String())
	}
}

func TestResolveRustCargoLock(t *testing.T) {
	tmp := t.TempDir()
	cargoHome := filepath.Join(tmp, "cargo")
	proj := filepath.Join(tmp, "rustapp")
	t.Setenv("CARGO_HOME", cargoHome)

	crateSrc := filepath.Join(cargoHome, "registry", "src", "index.crates.io-abc", "my-crate-0.4.2", "src")
	if err := os.MkdirAll(crateSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crateSrc, "lib.rs"), []byte(`//! Fast parser crate.

/// Parses an input buffer.
pub fn parse(input: &str) -> Result<Node, Error> {
    todo!()
}

/// AST node.
pub struct Node {
    pub kind: u8,
}

impl Node {
    /// Returns node byte length.
    pub fn len(&self) -> usize { 0 }
}

fn private_fn() {}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "Cargo.toml"), []byte("[package]\nname = \"app\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "Cargo.lock"), []byte("[[package]]\nname = \"my-crate\"\nversion = \"0.4.2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := runTo([]string{"--dir", proj, "my_crate", "parse"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("rust doc failed: code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	if !strings.Contains(got, "0.4.2 (rust)") || !strings.Contains(got, "pub fn parse(input: &str)") || !strings.Contains(got, "Parses an input buffer") {
		t.Errorf("unexpected rust doc output:\n%s", got)
	}
}

func TestResolveJSNodeModules(t *testing.T) {
	tmp := t.TempDir()
	pkgDir := filepath.Join(tmp, "node_modules", "tiny-router")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "package.json"), []byte(`{"name":"web"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), []byte(`{"name":"tiny-router","version":"2.1.0","types":"./index.d.ts"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "index.d.ts"), []byte(`export * from './route';
/** Creates a router instance. */
export declare function createRouter(base?: string): Router;
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "route.d.ts"), []byte(`/** Route table handle. */
export interface Router {
  push(path: string): void;
  readonly current: string;
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := runTo([]string{"--dir", tmp, "tiny-router", "Router"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("js doc failed: code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"2.1.0 (js)", "interface Router", "push(path: string): void"} {
		if !strings.Contains(got, want) {
			t.Errorf("js doc missing %q:\n%s", want, got)
		}
	}
}

func TestResolvePythonVenv(t *testing.T) {
	tmp := t.TempDir()
	sp := filepath.Join(tmp, ".venv", "lib", "python3.12", "site-packages")
	pkgDir := filepath.Join(sp, "fastkit")
	distDir := filepath.Join(sp, "fastkit-1.5.0.dist-info")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "pyproject.toml"), []byte("[project]\nname = \"demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "METADATA"), []byte("Name: fastkit\nVersion: 1.5.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "__init__.py"), []byte(`"""Fastkit toolkit."""

class Engine:
    """Runs tasks quickly."""

    def start(self, workers: int = 4) -> None:
        """Start worker pool."""
        pass

def run_job(name: str, retries: int = 1) -> bool:
    """Execute one named job."""
    return True
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := runTo([]string{"--dir", tmp, "fastkit", "Engine"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("py doc failed: code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"1.5.0 (py)", "class Engine", "def start(self, workers: int = 4) -> None", "Runs tasks quickly."} {
		if !strings.Contains(got, want) {
			t.Errorf("py doc missing %q:\n%s", want, got)
		}
	}
}
