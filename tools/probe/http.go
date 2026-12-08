package probe

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Vaspyyy/prism/report"
	"github.com/Vaspyyy/prism/tools/peek"
)

// HTTPResult is the prism/1 JSON payload for `prism probe http`.
type HTTPResult struct {
	Kind        string            `json:"kind"`
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	FinalURL    string            `json:"final_url,omitempty"`
	Status      int               `json:"status"`
	StatusText  string            `json:"status_text"`
	Proto       string            `json:"proto,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Bytes       int               `json:"bytes"`
	Truncated   bool              `json:"truncated,omitempty"`
	TimingMS    HTTPTiming        `json:"timing_ms"`
	Headers     map[string]string `json:"headers,omitempty"`
	BodyKind    string            `json:"body_kind"`
	BodyTitle   string            `json:"body_title,omitempty"`
	BodySummary string            `json:"body_summary,omitempty"`
}

// HTTPTiming records millisecond timings for an HTTP request.
type HTTPTiming struct {
	DNS     float64 `json:"dns,omitempty"`
	Connect float64 `json:"connect,omitempty"`
	TLS     float64 `json:"tls,omitempty"`
	TTFB    float64 `json:"ttfb"`
	Total   float64 `json:"total"`
}

var httpMethods = map[string]bool{
	"GET": true, "POST": true, "PUT": true, "PATCH": true,
	"DELETE": true, "HEAD": true, "OPTIONS": true,
}

func runHTTP(args, fullArgs []string, stdout, stderr io.Writer) int {
	var headers []string
	var body string
	timeout := 15 * time.Second
	follow := true
	allHeaders := false
	budget := 30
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
		case a == "--no-follow":
			follow = false
		case a == "--headers":
			allHeaders = true
		case (a == "-H" || a == "--header") && i+1 < len(args):
			i++
			headers = append(headers, args[i])
		case (a == "-d" || a == "--data" || a == "--body") && i+1 < len(args):
			i++
			body = args[i]
		case a == "--timeout" && i+1 < len(args):
			i++
			d, err := time.ParseDuration(args[i])
			if err != nil {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --timeout: "+args[i])
			}
			timeout = d
		case (a == "-b" || a == "--budget") && i+1 < len(args):
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "invalid --budget: "+args[i])
			}
			budget = n
		case strings.HasPrefix(a, "-"):
			return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "unknown flag: "+a)
		default:
			pos = append(pos, a)
		}
	}

	if len(pos) == 0 {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeUsage, "usage: prism probe http [METHOD] <url> [body]")
	}

	method := "GET"
	var rawURL string
	if httpMethods[strings.ToUpper(pos[0])] && len(pos) >= 2 {
		method = strings.ToUpper(pos[0])
		rawURL = pos[1]
		if len(pos) >= 3 && body == "" {
			body = pos[2]
		}
	} else {
		rawURL = pos[0]
		if len(pos) >= 2 && body == "" {
			body = pos[1]
		}
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "http://" + rawURL
	}

	res, err := doHTTPProbe(method, rawURL, body, headers, timeout, follow, allHeaders, budget)
	if err != nil {
		return failOut(jsonMode, fullArgs, stdout, stderr, report.CodeFailed, err.Error())
	}

	if jsonMode {
		return writeEnvelope(fullArgs, res, nil, stdout)
	}
	renderHTTP(stdout, res)
	return 0
}

func doHTTPProbe(method, rawURL, body string, headers []string, timeout time.Duration, follow, allHeaders bool, budget int) (*HTTPResult, error) {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var tStart, tDNSStart, tConnStart, tTLSStart time.Time
	var dnsDur, connDur, tlsDur, ttfbDur time.Duration

	trace := &httptrace.ClientTrace{
		DNSStart:     func(httptrace.DNSStartInfo) { tDNSStart = time.Now() },
		DNSDone:      func(httptrace.DNSDoneInfo) { dnsDur = time.Since(tDNSStart) },
		ConnectStart: func(string, string) { tConnStart = time.Now() },
		ConnectDone:  func(string, string, error) { connDur = time.Since(tConnStart) },
		TLSHandshakeStart: func() {
			tTLSStart = time.Now()
		},
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			tlsDur = time.Since(tTLSStart)
		},
		GotFirstResponseByte: func() {
			ttfbDur = time.Since(tStart)
		},
	}

	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, rawURL, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "prism-probe/"+version)
	hasCT := false
	for _, h := range headers {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		req.Header.Add(k, v)
		if strings.EqualFold(k, "Content-Type") {
			hasCT = true
		}
	}
	if body != "" && !hasCT {
		trim := strings.TrimSpace(body)
		if strings.HasPrefix(trim, "{") || strings.HasPrefix(trim, "[") {
			req.Header.Set("Content-Type", "application/json")
		}
	}

	client := &http.Client{Timeout: timeout}
	if !follow {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}

	tStart = time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	const maxRead = 4 << 20
	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, maxRead+1))
	if err != nil {
		return nil, err
	}
	totalDur := time.Since(tStart)
	if ttfbDur == 0 {
		ttfbDur = totalDur
	}
	truncated := len(rawBody) > maxRead
	if truncated {
		rawBody = rawBody[:maxRead]
	}

	ct := resp.Header.Get("Content-Type")
	res := &HTTPResult{
		Kind:        "http",
		Method:      method,
		URL:         rawURL,
		Status:      resp.StatusCode,
		StatusText:  resp.Status,
		Proto:       resp.Proto,
		ContentType: ct,
		Bytes:       len(rawBody),
		Truncated:   truncated,
		TimingMS: HTTPTiming{
			DNS:     msFloat(dnsDur),
			Connect: msFloat(connDur),
			TLS:     msFloat(tlsDur),
			TTFB:    msFloat(ttfbDur),
			Total:   msFloat(totalDur),
		},
		Headers: pickHeaders(resp.Header, allHeaders),
	}
	if resp.Request != nil && resp.Request.URL != nil && resp.Request.URL.String() != rawURL {
		res.FinalURL = resp.Request.URL.String()
	}

	res.BodyKind, res.BodyTitle, res.BodySummary = summarizeHTTPBody(rawBody, ct, budget)
	return res, nil
}

func msFloat(d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(d.Microseconds()) / 1000.0
}

func pickHeaders(h http.Header, all bool) map[string]string {
	out := make(map[string]string)
	if all {
		for k, vals := range h {
			out[k] = strings.Join(vals, "; ")
		}
		return out
	}
	important := []string{
		"Content-Type", "Content-Length", "Location", "Cache-Control",
		"Server", "X-Powered-By", "WWW-Authenticate", "Retry-After",
		"X-RateLimit-Remaining", "X-Request-Id", "ETag",
	}
	for _, k := range important {
		if v := h.Get(k); v != "" {
			out[k] = v
		}
	}
	if cookies := h.Values("Set-Cookie"); len(cookies) > 0 {
		out["Set-Cookie"] = fmt.Sprintf("(%d cookie(s))", len(cookies))
	}
	return out
}

func summarizeHTTPBody(body []byte, contentType string, budget int) (kind, title, summary string) {
	if len(body) == 0 {
		return "empty", "", ""
	}
	ctLow := strings.ToLower(contentType)
	trim := bytes.TrimSpace(body)

	// JSON / JSONL -> peek in-process.
	if strings.Contains(ctLow, "json") || (len(trim) > 0 && (trim[0] == '{' || trim[0] == '[')) {
		if strings.Contains(ctLow, "ndjson") || strings.Contains(ctLow, "jsonl") {
			return "jsonl", "", peek.SummarizeBytes(body, "jsonl", budget)
		}
		return "json", "", peek.SummarizeBytes(body, "json", budget)
	}

	// HTML -> extract title, heading, visible text (never dump 50 KB HTML stack traces).
	if strings.Contains(ctLow, "html") || bytes.HasPrefix(bytes.ToLower(trim), []byte("<!doctype html")) || bytes.HasPrefix(bytes.ToLower(trim), []byte("<html")) {
		title, text := summarizeHTML(string(body), budget)
		return "html", title, text
	}

	// CSV / TSV.
	if strings.Contains(ctLow, "csv") {
		return "csv", "", peek.SummarizeBytes(body, "csv", budget)
	}

	// Binary check.
	if bytes.IndexByte(body[:min(len(body), 512)], 0) >= 0 {
		return "binary", "", fmt.Sprintf("binary payload (%d bytes, %s)", len(body), contentType)
	}

	// Plain text / XML / logs -> peek text summary.
	return "text", "", peek.SummarizeBytes(body, "text", budget)
}

var (
	reHTMLScript = regexp.MustCompile(`(?is)<(script|style|noscript|svg|head)\b[^>]*>.*?</(script|style|noscript|svg|head)>`)
	reHTMLTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reHTMLTag    = regexp.MustCompile(`(?s)<[^>]+>`)
)

func summarizeHTML(html string, budget int) (title, summary string) {
	if m := reHTMLTitle.FindStringSubmatch(html); m != nil {
		title = strings.Join(strings.Fields(decodeHTMLEntities(m[1])), " ")
	}
	stripped := reHTMLScript.ReplaceAllString(html, "\n")
	stripped = reHTMLTag.ReplaceAllString(stripped, "\n")
	stripped = decodeHTMLEntities(stripped)

	maxLines := budget
	if maxLines <= 0 || maxLines > 18 {
		maxLines = 18
	}
	var out []string
	totalLines := 0
	for _, raw := range strings.Split(stripped, "\n") {
		line := strings.Join(strings.Fields(raw), " ")
		if line == "" {
			continue
		}
		totalLines++
		if len(out) < maxLines {
			if len(line) > 120 {
				line = line[:119] + "…"
			}
			out = append(out, line)
		}
	}
	if totalLines > len(out) {
		out = append(out, fmt.Sprintf("… (%d more visible text lines omitted)", totalLines-len(out)))
	}
	return title, strings.Join(out, "\n")
}

func decodeHTMLEntities(s string) string {
	r := strings.NewReplacer(
		"&amp;", "&", "&lt;", "<", "&gt;", ">",
		"&quot;", `"`, "&#39;", "'", "&apos;", "'", "&nbsp;", " ",
	)
	return r.Replace(s)
}

func renderHTTP(w io.Writer, res *HTTPResult) {
	fmt.Fprintf(w, "%s %s -> %s (%s, %s)\n",
		res.Method, res.URL, res.StatusText, formatSize(res.Bytes), formatTiming(res.TimingMS))
	if res.FinalURL != "" {
		fmt.Fprintf(w, "  redirected -> %s\n", res.FinalURL)
	}
	if len(res.Headers) > 0 {
		keys := make([]string, 0, len(res.Headers))
		for k := range res.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, res.Headers[k]))
		}
		fmt.Fprintf(w, "  headers: %s\n", strings.Join(parts, " · "))
	}
	if res.BodyTitle != "" {
		fmt.Fprintf(w, "  title: %s\n", res.BodyTitle)
	}
	if res.BodySummary != "" {
		fmt.Fprintf(w, "\nbody (%s):\n", res.BodyKind)
		for _, line := range strings.Split(res.BodySummary, "\n") {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}

func formatTiming(t HTTPTiming) string {
	parts := []string{fmt.Sprintf("total %.1fms", t.Total)}
	if t.TTFB > 0 && t.TTFB != t.Total {
		parts = append(parts, fmt.Sprintf("ttfb %.1fms", t.TTFB))
	}
	if t.DNS > 0.5 {
		parts = append(parts, fmt.Sprintf("dns %.1fms", t.DNS))
	}
	if t.TLS > 0.5 {
		parts = append(parts, fmt.Sprintf("tls %.1fms", t.TLS))
	}
	return strings.Join(parts, ", ")
}

func formatSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	}
}
