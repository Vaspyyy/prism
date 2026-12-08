package tui

import "testing"

func TestParseKittyKeys(t *testing.T) {
	cases := []struct {
		in   string
		name string
		text string
	}{
		{"\x1b[27u", "esc", ""},
		{"\x1b[13u", "enter", ""},
		{"\x1b[9u", "tab", ""},
		{"\x1b[9;2u", "shift+tab", ""},
		{"\x1b[127u", "backspace", ""},
		{"\x1b[102;5u", "ctrl+f", ""},
		{"\x1b[111;5u", "ctrl+o", ""},
		{"\x1b[120;3u", "alt+x", ""},
		{"\x1b[97;2u", "A", "A"},
		{"\x1b[97u", "a", "a"},
		{"\x0f", "ctrl+o", ""},
	}
	for _, c := range cases {
		ks := parseKeys([]byte(c.in))
		if len(ks) != 1 || ks[0].name != c.name || ks[0].text != c.text {
			t.Errorf("parseKeys(%q) = %+v, want {name:%q text:%q}", c.in, ks, c.name, c.text)
		}
	}
}
