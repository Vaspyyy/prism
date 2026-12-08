package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/report"
)

// DBResult is the prism/1 JSON payload for `prism probe db`.
type DBResult struct {
	Kind    string        `json:"kind"`
	Engine  string        `json:"engine"` // sqlite, postgres, mysql
	Target  string        `json:"target"`
	Tables  []TableSchema `json:"tables,omitempty"`
	Query   string        `json:"query,omitempty"`
	Columns []string      `json:"columns,omitempty"`
	Rows    [][]string    `json:"rows,omitempty"`
	Total   int           `json:"total_rows,omitempty"`
	Clipped bool          `json:"clipped,omitempty"`
}

// TableSchema describes one table in a database schema map.
type TableSchema struct {
	Name        string   `json:"name"`
	RowCount    int64    `json:"row_count"`
	Columns     []string `json:"columns"`
	Indexes     []string `json:"indexes,omitempty"`
	ForeignKeys []string `json:"foreign_keys,omitempty"`
}

func looksLikeDBTarget(s string) bool {
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "sqlite://") || strings.HasPrefix(low, "postgres://") ||
		strings.HasPrefix(low, "postgresql://") || strings.HasPrefix(low, "mysql://") {
		return true
	}
	for _, ext := range []string{".db", ".sqlite", ".sqlite3", ".db3"} {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	return false
}

func runDB(args, fullArgs []string, stdout, stderr io.Writer) int {
	var query string
	limit := 25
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
		case (a == "-q" || a == "--query") && i+1 < len(args):
			i++
			query = args[i]
		case strings.HasPrefix(a, "--query="):
			query = strings.TrimPrefix(a, "--query=")
		case (a == "--limit" || a == "-n") && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 1 {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --limit: "+args[i])
			}
			limit = n
		case strings.HasPrefix(a, "-"):
			return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "unknown flag: "+a)
		default:
			pos = append(pos, a)
		}
	}

	if len(pos) == 0 {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "usage: prism probe db <sqlite|url> [sql]")
	}
	target := pos[0]
	if query == "" && len(pos) > 1 {
		query = strings.Join(pos[1:], " ")
	}
	if query != "" {
		if err := validateReadOnlySQL(query); err != nil {
			return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, err.Error())
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	low := strings.ToLower(target)
	var (
		res *DBResult
		err error
	)
	switch {
	case strings.HasPrefix(low, "postgres://") || strings.HasPrefix(low, "postgresql://"):
		res, err = probePostgres(ctx, target, query, limit)
	case strings.HasPrefix(low, "mysql://"):
		res, err = probeMySQL(ctx, target, query, limit)
	default:
		dbPath := strings.TrimPrefix(target, "sqlite://")
		res, err = probeSQLite(ctx, dbPath, query, limit)
	}
	if err != nil {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, err.Error())
	}

	var nexts []report.Next
	if query == "" && len(res.Tables) > 0 {
		nexts = append(nexts, report.Next{
			Cmd: fmt.Sprintf(`prism probe db %s "SELECT * FROM %s LIMIT 5"`, target, res.Tables[0].Name),
			Why: "sample rows from " + res.Tables[0].Name,
		})
	}

	if jsonMode {
		return writeEnvelope(fullArgs, res, nexts, stdout)
	}
	renderDB(stdout, res, nexts)
	return 0
}

var reMutatingSQL = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|DROP|ALTER|CREATE|REPLACE|TRUNCATE|ATTACH|DETACH|VACUUM|REINDEX|GRANT|REVOKE)\b`)

func validateReadOnlySQL(sql string) error {
	s := strings.TrimSpace(sql)
	if s == "" {
		return nil
	}
	if reMutatingSQL.MatchString(s) {
		return fmt.Errorf("refusing non-read-only SQL statement (probe db is strictly read-only)")
	}
	if strings.HasPrefix(strings.ToUpper(s), "PRAGMA") && strings.Contains(s, "=") {
		return fmt.Errorf("refusing mutating PRAGMA assignment (probe db is strictly read-only)")
	}
	return nil
}

func probeSQLite(ctx context.Context, dbPath, query string, limit int) (*DBResult, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(absPath); err != nil {
		return nil, err
	}

	// Prefer python3 stdlib sqlite3 (always available on Linux/macOS, clean JSON output,
	// true URI read-only mode), with fallback to sqlite3 CLI.
	if pyPath, err := exec.LookPath("python3"); err == nil {
		return probeSQLiteViaPython(ctx, pyPath, absPath, dbPath, query, limit)
	}
	if sqlPath, err := exec.LookPath("sqlite3"); err == nil {
		return probeSQLiteViaCLI(ctx, sqlPath, absPath, dbPath, query, limit)
	}
	return nil, fmt.Errorf("neither python3 nor sqlite3 CLI found on PATH to read %s", dbPath)
}

const pySQLiteScript = `
import json, sqlite3, sys
path, query, limit = sys.argv[1], sys.argv[2], int(sys.argv[3])
uri = "file:" + path + "?mode=ro"
con = sqlite3.connect(uri, uri=True)
cur = con.cursor()
if not query:
    tables = [r[0] for r in cur.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")]
    out = []
    for t in tables:
        q = '"' + t.replace('"', '""') + '"'
        cnt = cur.execute(f"SELECT COUNT(*) FROM {q}").fetchone()[0]
        cols = []
        for cid, name, typ, notnull, dflt, pk in cur.execute(f"PRAGMA table_info({q})"):
            parts = [name]
            if typ: parts.append(typ)
            if pk: parts.append("PK")
            if notnull and not pk: parts.append("NOT NULL")
            cols.append(" ".join(parts))
        idxs = []
        for seq, iname, uniq, origin, partial in cur.execute(f"PRAGMA index_list({q})"):
            icols = [r[2] for r in cur.execute(f"PRAGMA index_info(\"{iname.replace(chr(34), chr(34)*2)}\")") if r[2]]
            tag = "UNIQUE " if uniq else ""
            idxs.append(f"{tag}{iname}({', '.join(icols)})")
        fks = []
        for fid, seq, tbl, frm, to, *_ in cur.execute(f"PRAGMA foreign_key_list({q})"):
            fks.append(f"{frm} -> {tbl}.{to}")
        out.append({"name": t, "row_count": cnt, "columns": cols, "indexes": idxs, "foreign_keys": fks})
    print(json.dumps({"tables": out}))
else:
    cur.execute(query)
    cols = [d[0] for d in (cur.description or [])]
    rows = cur.fetchmany(limit + 1)
    clipped = len(rows) > limit
    if clipped: rows = rows[:limit]
    str_rows = [[("NULL" if v is None else str(v)) for v in r] for r in rows]
    print(json.dumps({"columns": cols, "rows": str_rows, "clipped": clipped}))
`

func probeSQLiteViaPython(ctx context.Context, pyPath, absPath, displayPath, query string, limit int) (*DBResult, error) {
	cmd := exec.CommandContext(ctx, pyPath, "-c", pySQLiteScript, absPath, query, strconv.Itoa(limit))
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("sqlite read failed: %s", msg)
	}
	res := &DBResult{
		Kind:   "db",
		Engine: "sqlite",
		Target: displayPath,
		Query:  query,
	}
	if query == "" {
		var payload struct {
			Tables []TableSchema `json:"tables"`
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			return nil, err
		}
		res.Tables = payload.Tables
	} else {
		var payload struct {
			Columns []string   `json:"columns"`
			Rows    [][]string `json:"rows"`
			Clipped bool       `json:"clipped"`
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			return nil, err
		}
		res.Columns = payload.Columns
		res.Rows = payload.Rows
		res.Total = len(payload.Rows)
		res.Clipped = payload.Clipped
	}
	return res, nil
}

func probeSQLiteViaCLI(ctx context.Context, sqlPath, absPath, displayPath, query string, limit int) (*DBResult, error) {
	res := &DBResult{
		Kind:   "db",
		Engine: "sqlite",
		Target: displayPath,
		Query:  query,
	}
	if query == "" {
		cmd := exec.CommandContext(ctx, sqlPath, "-readonly", absPath, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name;")
		raw, err := cmd.Output()
		if err != nil {
			return nil, err
		}
		for _, name := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			cntOut, _ := exec.CommandContext(ctx, sqlPath, "-readonly", absPath, fmt.Sprintf(`SELECT COUNT(*) FROM "%s";`, name)).Output()
			cnt, _ := strconv.ParseInt(strings.TrimSpace(string(cntOut)), 10, 64)
			colOut, _ := exec.CommandContext(ctx, sqlPath, "-readonly", absPath, fmt.Sprintf(`PRAGMA table_info("%s");`, name)).Output()
			var cols []string
			for _, line := range strings.Split(strings.TrimSpace(string(colOut)), "\n") {
				parts := strings.Split(line, "|")
				if len(parts) >= 3 {
					cols = append(cols, strings.TrimSpace(parts[1]+" "+parts[2]))
				}
			}
			res.Tables = append(res.Tables, TableSchema{Name: name, RowCount: cnt, Columns: cols})
		}
		return res, nil
	}

	cmd := exec.CommandContext(ctx, sqlPath, "-readonly", "-header", "-separator", "\t", absPath, query)
	raw, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) > 0 && lines[0] != "" {
		res.Columns = strings.Split(lines[0], "\t")
		for _, l := range lines[1:] {
			if len(res.Rows) >= limit {
				res.Clipped = true
				break
			}
			res.Rows = append(res.Rows, strings.Split(l, "\t"))
		}
		res.Total = len(res.Rows)
	}
	return res, nil
}

func probePostgres(ctx context.Context, url, query string, limit int) (*DBResult, error) {
	psql, err := exec.LookPath("psql")
	if err != nil {
		return nil, fmt.Errorf("psql not found on PATH for PostgreSQL inspection")
	}
	res := &DBResult{Kind: "db", Engine: "postgres", Target: redactURL(url), Query: query}
	if query == "" {
		schemaSQL := `SELECT c.relname, COALESCE(c.reltuples::bigint, 0), string_agg(a.attname || ' ' || format_type(a.atttypid, a.atttypmod), ', ' ORDER BY a.attnum)
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
WHERE n.nspname = 'public' AND c.relkind = 'r'
GROUP BY c.relname, c.reltuples ORDER BY c.relname;`
		out, err := exec.CommandContext(ctx, psql, url, "-X", "-A", "-t", "-F", "\t", "-c", schemaSQL).Output()
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line == "" {
				continue
			}
			parts := strings.SplitN(line, "\t", 3)
			if len(parts) < 3 {
				continue
			}
			cnt, _ := strconv.ParseInt(parts[1], 10, 64)
			res.Tables = append(res.Tables, TableSchema{
				Name:     parts[0],
				RowCount: cnt,
				Columns:  strings.Split(parts[2], ", "),
			})
		}
		return res, nil
	}
	roSQL := "BEGIN TRANSACTION READ ONLY; " + strings.TrimSuffix(strings.TrimSpace(query), ";") + "; COMMIT;"
	out, err := exec.CommandContext(ctx, psql, url, "-X", "-A", "-F", "\t", "-c", roSQL).Output()
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > 0 {
		res.Columns = strings.Split(lines[0], "\t")
		for _, l := range lines[1:] {
			if strings.HasPrefix(l, "(") && strings.HasSuffix(l, "rows)") {
				break
			}
			if len(res.Rows) >= limit {
				res.Clipped = true
				break
			}
			res.Rows = append(res.Rows, strings.Split(l, "\t"))
		}
		res.Total = len(res.Rows)
	}
	return res, nil
}

func probeMySQL(ctx context.Context, url, query string, limit int) (*DBResult, error) {
	if _, err := exec.LookPath("mysql"); err != nil {
		return nil, fmt.Errorf("mysql CLI not found on PATH for MySQL inspection")
	}
	return nil, fmt.Errorf("mysql inspection requires mysql CLI credentials flags; use sqlite or postgres:// URLs")
}

func redactURL(u string) string {
	idx := strings.Index(u, "://")
	if idx < 0 {
		return u
	}
	at := strings.Index(u[idx+3:], "@")
	if at < 0 {
		return u
	}
	return u[:idx+3] + "***@" + u[idx+3+at+1:]
}

func renderDB(w io.Writer, res *DBResult, nexts []report.Next) {
	if res.Query == "" {
		fmt.Fprintf(w, "%s (%s) — %d tables\n", res.Target, res.Engine, len(res.Tables))
		for _, t := range res.Tables {
			fmt.Fprintf(w, "\n%s (%d rows)\n", t.Name, t.RowCount)
			fmt.Fprintf(w, "  cols: %s\n", strings.Join(t.Columns, ", "))
			if len(t.Indexes) > 0 {
				fmt.Fprintf(w, "  idx:  %s\n", strings.Join(t.Indexes, ", "))
			}
			if len(t.ForeignKeys) > 0 {
				fmt.Fprintf(w, "  fk:   %s\n", strings.Join(t.ForeignKeys, ", "))
			}
		}
	} else {
		fmt.Fprintf(w, "%s (%s) — %d row(s)", res.Target, res.Engine, len(res.Rows))
		if res.Clipped {
			fmt.Fprint(w, " (clipped)")
		}
		fmt.Fprintln(w)
		if len(res.Columns) > 0 {
			widths := make([]int, len(res.Columns))
			for i, c := range res.Columns {
				widths[i] = len(c)
			}
			const maxCell = 42
			for _, row := range res.Rows {
				for i := 0; i < len(row) && i < len(widths); i++ {
					l := len(row[i])
					if l > maxCell {
						l = maxCell
					}
					if l > widths[i] {
						widths[i] = l
					}
				}
			}
			writeRow := func(vals []string) {
				var parts []string
				for i := 0; i < len(widths); i++ {
					v := ""
					if i < len(vals) {
						v = strings.ReplaceAll(vals[i], "\n", " ")
					}
					if len(v) > maxCell {
						v = v[:maxCell-1] + "…"
					}
					parts = append(parts, fmt.Sprintf("%-*s", widths[i], v))
				}
				fmt.Fprintln(w, "  "+strings.Join(parts, "  "))
			}
			writeRow(res.Columns)
			sep := make([]string, len(widths))
			for i, wd := range widths {
				sep[i] = strings.Repeat("-", wd)
			}
			writeRow(sep)
			for _, row := range res.Rows {
				writeRow(row)
			}
		}
	}
	if len(nexts) > 0 {
		fmt.Fprintln(w)
		for _, n := range nexts {
			fmt.Fprintf(w, "next: %s   %s\n", n.Cmd, n.Why)
		}
	}
}
