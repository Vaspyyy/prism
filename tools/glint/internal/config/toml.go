package config

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// parseTOML parses the TOML subset used by glint's config.toml:
// comments, bare/quoted/dotted keys, [table] / [themes.name] headers,
// strings (basic, literal, multiline), bools, numbers, arrays, and inline tables.
func parseTOML(src string) (map[string]any, error) {
	if strings.HasPrefix(src, "\xef\xbb\xbf") {
		src = src[3:]
	}
	p := &tomlParser{src: src, line: 1}
	root := map[string]any{}
	cur := root

	for {
		p.skipWSAndComments()
		if p.eof() {
			return root, nil
		}
		if p.peek() == '[' {
			p.pos++
			if p.peek() == '[' {
				return nil, p.errf("array of tables not supported")
			}
			keys, err := p.parseKeyPath()
			if err != nil {
				return nil, err
			}
			p.skipInlineWS()
			if p.peek() != ']' {
				return nil, p.errf("expected ']'")
			}
			p.pos++
			if err := p.expectLineEnd(); err != nil {
				return nil, err
			}
			tbl, err := ensureTable(root, keys)
			if err != nil {
				return nil, p.errf("%v", err)
			}
			cur = tbl
			continue
		}
		keys, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipInlineWS()
		if p.peek() != '=' {
			return nil, p.errf("expected '=' after key %q", strings.Join(keys, "."))
		}
		p.pos++
		p.skipInlineWS()
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if err := p.expectLineEnd(); err != nil {
			return nil, err
		}
		target := cur
		if len(keys) > 1 {
			target, err = ensureTable(cur, keys[:len(keys)-1])
			if err != nil {
				return nil, p.errf("%v", err)
			}
		}
		last := keys[len(keys)-1]
		if _, exists := target[last]; exists {
			return nil, p.errf("duplicate key %q", strings.Join(keys, "."))
		}
		target[last] = val
	}
}

func ensureTable(root map[string]any, path []string) (map[string]any, error) {
	cur := root
	for _, k := range path {
		next, ok := cur[k]
		if !ok {
			m := map[string]any{}
			cur[k] = m
			cur = m
			continue
		}
		m, ok := next.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("key %q is not a table", k)
		}
		cur = m
	}
	return cur, nil
}

type tomlParser struct {
	src  string
	pos  int
	line int
}

func (p *tomlParser) eof() bool { return p.pos >= len(p.src) }

func (p *tomlParser) peek() byte {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *tomlParser) errf(format string, args ...any) error {
	return fmt.Errorf("line %d: %s", p.line, fmt.Sprintf(format, args...))
}

func (p *tomlParser) skipInlineWS() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *tomlParser) skipWSAndComments() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\r':
			p.pos++
		case '\n':
			p.pos++
			p.line++
		case '#':
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
		default:
			return
		}
	}
}

func (p *tomlParser) expectLineEnd() error {
	p.skipInlineWS()
	if p.eof() {
		return nil
	}
	switch p.src[p.pos] {
	case '#':
		for p.pos < len(p.src) && p.src[p.pos] != '\n' {
			p.pos++
		}
		if p.pos < len(p.src) && p.src[p.pos] == '\n' {
			p.pos++
			p.line++
		}
		return nil
	case '\r':
		p.pos++
		if p.pos < len(p.src) && p.src[p.pos] == '\n' {
			p.pos++
		}
		p.line++
		return nil
	case '\n':
		p.pos++
		p.line++
		return nil
	default:
		return p.errf("unexpected character %q", p.src[p.pos])
	}
}

func (p *tomlParser) parseKeyPath() ([]string, error) {
	var keys []string
	for {
		p.skipInlineWS()
		k, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
		p.skipInlineWS()
		if p.peek() != '.' {
			return keys, nil
		}
		p.pos++
	}
}

func (p *tomlParser) parseKey() (string, error) {
	if p.eof() {
		return "", p.errf("unexpected end of file expecting key")
	}
	switch p.peek() {
	case '"':
		return p.parseBasicString(false)
	case '\'':
		return p.parseLiteralString(false)
	}
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			p.pos++
		} else {
			break
		}
	}
	if p.pos == start {
		return "", p.errf("invalid key character %q", p.src[p.pos])
	}
	return p.src[start:p.pos], nil
}

func (p *tomlParser) parseValue() (any, error) {
	if p.eof() {
		return nil, p.errf("expected value")
	}
	switch p.peek() {
	case '"':
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			return p.parseBasicString(true)
		}
		return p.parseBasicString(false)
	case '\'':
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			return p.parseLiteralString(true)
		}
		return p.parseLiteralString(false)
	case '[':
		return p.parseArray()
	case '{':
		return p.parseInlineTable()
	}
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '#' || c == ',' || c == ']' || c == '}' {
			break
		}
		p.pos++
	}
	tok := p.src[start:p.pos]
	if tok == "" {
		return nil, p.errf("expected value")
	}
	switch tok {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	clean := strings.ReplaceAll(tok, "_", "")
	if n, err := strconv.ParseInt(clean, 0, 64); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(clean, 64); err == nil {
		return f, nil
	}
	return nil, p.errf("invalid value %q", tok)
}

func (p *tomlParser) parseBasicString(multi bool) (string, error) {
	if multi {
		p.pos += 3
		if p.peek() == '\r' {
			p.pos++
		}
		if p.peek() == '\n' {
			p.pos++
			p.line++
		}
	} else {
		p.pos++
	}
	var b strings.Builder
	for !p.eof() {
		if multi && strings.HasPrefix(p.src[p.pos:], `"""`) {
			p.pos += 3
			return b.String(), nil
		}
		c := p.src[p.pos]
		if !multi && c == '"' {
			p.pos++
			return b.String(), nil
		}
		if !multi && (c == '\n' || c == '\r') {
			return "", p.errf("unterminated string")
		}
		if c == '\n' {
			p.line++
		}
		if c == '\\' {
			p.pos++
			if p.eof() {
				return "", p.errf("unterminated escape")
			}
			esc := p.src[p.pos]
			p.pos++
			switch esc {
			case 'b':
				b.WriteByte('\b')
			case 't':
				b.WriteByte('\t')
			case 'n':
				b.WriteByte('\n')
			case 'f':
				b.WriteByte('\f')
			case 'r':
				b.WriteByte('\r')
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			case 'u', 'U':
				n := 4
				if esc == 'U' {
					n = 8
				}
				if p.pos+n > len(p.src) {
					return "", p.errf("short unicode escape")
				}
				cp, err := strconv.ParseUint(p.src[p.pos:p.pos+n], 16, 32)
				if err != nil || !utf8.ValidRune(rune(cp)) {
					return "", p.errf("invalid unicode escape")
				}
				b.WriteRune(rune(cp))
				p.pos += n
			case ' ', '\t', '\r', '\n':
				if !multi {
					return "", p.errf("invalid escape \\%c", esc)
				}
				if esc == '\n' {
					p.line++
				}
				for !p.eof() && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t' || p.src[p.pos] == '\r' || p.src[p.pos] == '\n') {
					if p.src[p.pos] == '\n' {
						p.line++
					}
					p.pos++
				}
			default:
				return "", p.errf("invalid escape \\%c", esc)
			}
			continue
		}
		b.WriteByte(c)
		p.pos++
	}
	return "", p.errf("unterminated string")
}

func (p *tomlParser) parseLiteralString(multi bool) (string, error) {
	if multi {
		p.pos += 3
		if p.peek() == '\r' {
			p.pos++
		}
		if p.peek() == '\n' {
			p.pos++
			p.line++
		}
		start := p.pos
		for !p.eof() {
			if strings.HasPrefix(p.src[p.pos:], `'''`) {
				s := p.src[start:p.pos]
				p.pos += 3
				return s, nil
			}
			if p.src[p.pos] == '\n' {
				p.line++
			}
			p.pos++
		}
		return "", p.errf("unterminated literal string")
	}
	p.pos++
	start := p.pos
	for !p.eof() {
		c := p.src[p.pos]
		if c == '\'' {
			s := p.src[start:p.pos]
			p.pos++
			return s, nil
		}
		if c == '\n' || c == '\r' {
			return "", p.errf("unterminated literal string")
		}
		p.pos++
	}
	return "", p.errf("unterminated literal string")
}

func (p *tomlParser) parseArray() ([]any, error) {
	p.pos++ // skip '['
	var arr []any
	for {
		p.skipWSAndComments()
		if p.eof() {
			return nil, p.errf("unterminated array")
		}
		if p.peek() == ']' {
			p.pos++
			return arr, nil
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
		p.skipWSAndComments()
		if p.peek() == ',' {
			p.pos++
			continue
		}
		if p.peek() == ']' {
			p.pos++
			return arr, nil
		}
		return nil, p.errf("expected ',' or ']' in array")
	}
}

func (p *tomlParser) parseInlineTable() (map[string]any, error) {
	p.pos++ // skip '{'
	tbl := map[string]any{}
	for {
		p.skipInlineWS()
		if p.eof() {
			return nil, p.errf("unterminated inline table")
		}
		if p.peek() == '}' {
			p.pos++
			return tbl, nil
		}
		keys, err := p.parseKeyPath()
		if err != nil {
			return nil, err
		}
		p.skipInlineWS()
		if p.peek() != '=' {
			return nil, p.errf("expected '=' in inline table")
		}
		p.pos++
		p.skipInlineWS()
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		target := tbl
		if len(keys) > 1 {
			target, err = ensureTable(tbl, keys[:len(keys)-1])
			if err != nil {
				return nil, p.errf("%v", err)
			}
		}
		target[keys[len(keys)-1]] = val
		p.skipInlineWS()
		if p.peek() == ',' {
			p.pos++
			continue
		}
		if p.peek() == '}' {
			p.pos++
			return tbl, nil
		}
		return nil, p.errf("expected ',' or '}' in inline table")
	}
}
