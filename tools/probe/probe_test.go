package probe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Vaspyyy/prism/report"
)

func TestProbeHTTPJSONAndHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"count":3,"items":[{"id":1,"name":"alpha"},{"id":2,"name":"beta"}]}`))
		case "/err":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			// Simulate a massive noisy HTML page with script tags.
			var b strings.Builder
			b.WriteString("<!doctype html><html><head><title>500 Internal Error</title><script>var secret='noise';</script></head><body><h1>Database Timeout</h1>")
			for i := 0; i < 60; i++ {
				b.WriteString(fmt.Sprintf("<p>Frame %d at handler.go:%d</p>", i, i+10))
			}
			b.WriteString("</body></html>")
			_, _ = w.Write([]byte(b.String()))
		}
	}))
	defer srv.Close()

	// JSON endpoint.
	var out, errBuf bytes.Buffer
	code := runTo([]string{"http", "GET", srv.URL + "/api"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("http json failed: code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	if !strings.Contains(got, "200 OK") || !strings.Contains(got, "body (json):") || !strings.Contains(got, "items") {
		t.Errorf("unexpected http json output:\n%s", got)
	}

	// Huge HTML error page -> budgeted, strips <script>, extracts <title>.
	out.Reset()
	code = runTo([]string{"http", srv.URL + "/err"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("http html failed: code=%d stderr=%s", code, errBuf.String())
	}
	got = out.String()
	if !strings.Contains(got, "500 Internal Server Error") || !strings.Contains(got, "title: 500 Internal Error") || !strings.Contains(got, "Database Timeout") {
		t.Errorf("unexpected http html output:\n%s", got)
	}
	if strings.Contains(got, "var secret") {
		t.Errorf("script tag leaked into HTML summary:\n%s", got)
	}
	if !strings.Contains(got, "omitted") {
		t.Errorf("expected HTML output to be budgeted:\n%s", got)
	}

	// JSON envelope validation.
	out.Reset()
	code = runTo([]string{"http", "--json", srv.URL + "/api"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("http --json failed: code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := report.Check(out.Bytes()); err != nil {
		t.Fatalf("report.Check failed: %v\n%s", err, out.String())
	}
}

func TestProbeDBSQLiteSchemaAndReadOnlyGuard(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	dbPath := filepath.Join(t.TempDir(), "app.sqlite")
	setup := `
import sqlite3, sys
con = sqlite3.connect(sys.argv[1])
con.executescript("""
CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL UNIQUE);
CREATE TABLE posts (id INTEGER PRIMARY KEY, user_id INTEGER REFERENCES users(id), title TEXT);
INSERT INTO users VALUES (1, 'a@example.com'), (2, 'b@example.com');
INSERT INTO posts VALUES (10, 1, 'hello');
""")
con.commit()
`
	if out, err := exec.Command("python3", "-c", setup, dbPath).CombinedOutput(); err != nil {
		t.Fatalf("setup sqlite db: %v (%s)", err, string(out))
	}

	// Schema overview.
	var out, errBuf bytes.Buffer
	code := runTo([]string{"db", dbPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("probe db schema failed: code=%d stderr=%s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"2 tables", "users (2 rows)", "posts (1 rows)", "user_id -> users.id", "next: prism probe db"} {
		if !strings.Contains(got, want) {
			t.Errorf("schema missing %q:\n%s", want, got)
		}
	}

	// Read-only query.
	out.Reset()
	code = runTo([]string{"db", dbPath, "SELECT id, email FROM users ORDER BY id"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("probe db query failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "a@example.com") || !strings.Contains(out.String(), "b@example.com") {
		t.Errorf("query output missing rows:\n%s", out.String())
	}

	// Mutating SQL must be rejected.
	out.Reset()
	errBuf.Reset()
	code = runTo([]string{"db", dbPath, "DELETE FROM users"}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected DELETE to be rejected")
	}

	// JSON envelope validation.
	out.Reset()
	code = runTo([]string{"db", "--json", dbPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("probe db --json failed: code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := report.Check(out.Bytes()); err != nil {
		t.Fatalf("report.Check failed: %v\n%s", err, out.String())
	}
}

func TestProbePortsDetectsLiveListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	var out, errBuf bytes.Buffer
	code := runTo([]string{"ports", "--port", strconv.Itoa(port), "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("probe ports failed: code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := report.Check(out.Bytes()); err != nil {
		t.Fatalf("report.Check failed: %v\n%s", err, out.String())
	}
	var env struct {
		Result PortsResult `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Result.Ports) == 0 || env.Result.Ports[0].Port != port {
		t.Fatalf("expected port %d in result, got %+v", port, env.Result.Ports)
	}
}
