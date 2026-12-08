package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Minimal zero-dependency MCP server (JSON-RPC 2.0 over newline-delimited stdio)
// exposing prism_brief and all 8 bundled CLI tools as structured MCP tools.

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func mcpToolDefs() []mcpToolDef {
	stdSchema := func(withStdin bool) map[string]any {
		props := map[string]any{
			"args": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "CLI arguments to pass to the tool",
			},
			"cwd": map[string]any{
				"type":        "string",
				"description": "Optional working directory",
			},
		}
		if withStdin {
			props["stdin"] = map[string]any{
				"type":        "string",
				"description": "Optional stdin content (e.g. splice SEARCH/REPLACE blocks or peek data)",
			}
		}
		return map[string]any{
			"type":       "object",
			"properties": props,
		}
	}

	defs := []mcpToolDef{
		{
			Name:        "prism_brief",
			Description: "Fast 'where am I' briefing: repo, stack, commands, changed symbols, focus, last crux failures, and next: suggestions.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"dir":        map[string]any{"type": "string", "description": "Directory to inspect (defaults to cwd)"},
					"no_context": map[string]any{"type": "boolean", "description": "Disable git/focus/last-run context"},
					"json":       map[string]any{"type": "boolean", "description": "Return prism/1 JSON envelope instead of text"},
				},
			},
		},
	}
	for _, t := range allTools {
		withStdin := t.name == "splice" || t.name == "peek"
		defs = append(defs, mcpToolDef{
			Name:        t.name,
			Description: t.desc,
			InputSchema: stdSchema(withStdin),
		})
	}
	return defs
}

func runMCP(stdin io.Reader, stdout, stderr io.Writer) int {
	selfExe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "prism mcp: %v\n", err)
		return 1
	}
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	enc := json.NewEncoder(stdout)

	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcReq
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(rpcResp{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}
		// Notifications have no id and expect no response.
		isNotif := len(req.ID) == 0 || string(req.ID) == "null"

		var resp rpcResp
		resp.JSONRPC = "2.0"
		resp.ID = req.ID

		switch req.Method {
		case "initialize":
			resp.Result = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "prism", "version": version},
			}
		case "notifications/initialized":
			continue
		case "ping":
			resp.Result = map[string]any{}
		case "tools/list":
			resp.Result = map[string]any{"tools": mcpToolDefs()}
		case "tools/call":
			result, rpcErr := handleMCPCall(selfExe, req.Params)
			if rpcErr != nil {
				resp.Error = rpcErr
			} else {
				resp.Result = result
			}
		default:
			if isNotif {
				continue
			}
			resp.Error = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
		}
		if !isNotif {
			if err := enc.Encode(resp); err != nil {
				return 1
			}
		}
	}
	return 0
}

func handleMCPCall(selfExe string, rawParams json.RawMessage) (map[string]any, *rpcError) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}
	}

	var cmdArgs []string
	var cwd string
	var stdinStr string
	timeout := 60 * time.Second

	if p.Name == "prism_brief" {
		cmdArgs = []string{"brief"}
		if v, ok := p.Arguments["dir"].(string); ok && v != "" {
			cmdArgs = append(cmdArgs, v)
		}
		if v, ok := p.Arguments["no_context"].(bool); ok && v {
			cmdArgs = append(cmdArgs, "--no-context")
		}
		if v, ok := p.Arguments["json"].(bool); ok && v {
			cmdArgs = append(cmdArgs, "--json")
		}
	} else {
		if _, ok := lookupTool(p.Name); !ok {
			return nil, &rpcError{Code: -32602, Message: "unknown tool: " + p.Name}
		}
		cmdArgs = []string{p.Name}
		if arr, ok := p.Arguments["args"].([]any); ok {
			for _, item := range arr {
				if s, ok := item.(string); ok {
					cmdArgs = append(cmdArgs, s)
				}
			}
		}
		if v, ok := p.Arguments["cwd"].(string); ok && v != "" {
			cwd = v
		}
		if v, ok := p.Arguments["stdin"].(string); ok {
			stdinStr = v
		}
		if p.Name == "crux" || p.Name == "trace" {
			timeout = 180 * time.Second
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, selfExe, cmdArgs...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	if stdinStr != "" {
		cmd.Stdin = strings.NewReader(stdinStr)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()

	isErr := false
	text := out.String()
	if err != nil {
		isErr = true
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			text += "error: " + err.Error()
		}
	}
	const maxMCPBytes = 256 << 10
	if len(text) > maxMCPBytes {
		text = text[:maxMCPBytes] + "\n… (truncated at 256 KiB)"
	}
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
		"isError": isErr,
	}, nil
}
