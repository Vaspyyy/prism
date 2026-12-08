package digest

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	// Go root-cause patterns
	goUndefRe = regexp.MustCompile(`^undefined: ([A-Za-z_][\w.]*)`)
	goCallRe  = regexp.MustCompile(`^(?:not enough|too many) arguments in call to ([A-Za-z_][\w.]*)`)
	goFieldRe = regexp.MustCompile(`\bhas no field or method ([A-Za-z_]\w*)`)

	// Rust root-cause patterns
	rustNotFoundRe = regexp.MustCompile(`^E04(?:25|12|33): cannot find (?:value|type|function|struct|trait|module|crate) ` + "`([^`]+)`")
	rustNoMethodRe = regexp.MustCompile(`^E0599: no (?:method|function or associated item) named ` + "`([^`]+)`")
	rustArityRe    = regexp.MustCompile(`^E0061: this (?:function|method) takes \d+ arguments?`)

	// TypeScript root-cause patterns
	tsNotFoundRe = regexp.MustCompile(`^TS2304: Cannot find name '([^']+)'`)
	tsNoPropRe   = regexp.MustCompile(`^TS2339: Property '([^']+)' does not exist`)
	tsArityRe    = regexp.MustCompile(`^TS2554: Expected \d+(?:-\d+)? arguments?, but got \d+`)
)

// dedupCascade collapses cascading Go/Rust/TypeScript compiler errors caused
// by one root symbol or signature change into 1 primary error + fallout count
// (keeping the primary error's full code frame and listing fallout locations).
func dedupCascade(items []*Item) []*Item {
	if len(items) < 2 {
		return items
	}
	type bucket struct {
		primary *Item
		sym     string
		fallout int
	}
	byKey := map[string]*bucket{}
	var out []*Item
	for _, it := range items {
		if it.Kind != "error" {
			out = append(out, it)
			continue
		}
		key, sym := cascadeKey(it.Title)
		if key == "" {
			out = append(out, it)
			continue
		}
		if b, ok := byKey[key]; ok {
			b.fallout += max(it.Count, 1)
			b.primary.Count += max(it.Count, 1)
			if it.Loc != "" {
				b.primary.Locs = append(b.primary.Locs, it.Loc)
			}
			b.primary.Locs = append(b.primary.Locs, it.Locs...)
			continue
		}
		b := &bucket{primary: it, sym: sym}
		byKey[key] = b
		out = append(out, it)
	}
	for _, b := range byKey {
		if b.fallout > 0 {
			note := fmt.Sprintf("root cause: +%d cascading %s", b.fallout, pluralWord(b.fallout, "error"))
			if b.sym != "" {
				note += fmt.Sprintf(" for `%s`", b.sym)
			}
			b.primary.Body = append(b.primary.Body, note)
		}
	}
	return out
}

func cascadeKey(title string) (key, sym string) {
	if m := goUndefRe.FindStringSubmatch(title); m != nil {
		return "go:undef:" + m[1], m[1]
	}
	if m := goCallRe.FindStringSubmatch(title); m != nil {
		return "go:call:" + m[1], m[1]
	}
	if m := goFieldRe.FindStringSubmatch(title); m != nil {
		return "go:field:" + m[1], m[1]
	}
	if m := rustNotFoundRe.FindStringSubmatch(title); m != nil {
		return "rs:notfound:" + m[1], m[1]
	}
	if m := rustNoMethodRe.FindStringSubmatch(title); m != nil {
		return "rs:nomethod:" + m[1], m[1]
	}
	if rustArityRe.MatchString(title) {
		return "rs:arity:" + strings.SplitN(title, " but ", 2)[0], ""
	}
	if m := tsNotFoundRe.FindStringSubmatch(title); m != nil {
		return "ts:notfound:" + m[1], m[1]
	}
	if m := tsNoPropRe.FindStringSubmatch(title); m != nil {
		return "ts:noprop:" + m[1], m[1]
	}
	if tsArityRe.MatchString(title) {
		return "ts:arity:" + strings.SplitN(title, ", but got", 2)[0], ""
	}
	return "", ""
}

func pluralWord(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
