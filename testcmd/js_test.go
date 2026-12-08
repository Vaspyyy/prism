package testcmd

import (
	"testing"

	"github.com/Vaspyyy/prism/ref"
)

func TestJSRerunVitestJestBun(t *testing.T) {
	failed := []Failed{
		{Target: ref.Target{Path: "src/math.test.ts", Name: "adds numbers"}, Printed: "adds numbers"},
	}
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"vitest", []string{"vitest", "run"}, "vitest run src/math.test.ts -t 'adds numbers'"},
		{"npx vitest", []string{"npx", "vitest", "--watch"}, "npx vitest run src/math.test.ts -t 'adds numbers'"},
		{"pnpm vitest", []string{"pnpm", "vitest", "--project", "unit"}, "pnpm vitest run --project unit src/math.test.ts -t 'adds numbers'"},
		{"jest", []string{"jest", "--runInBand"}, "jest --runInBand src/math.test.ts -t 'adds numbers'"},
		{"npx jest", []string{"npx", "jest"}, "npx jest src/math.test.ts -t 'adds numbers'"},
		{"bun test", []string{"bun", "test"}, "bun test src/math.test.ts -t 'adds numbers'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd, ok := Rerun("/repo", "/repo", c.argv, failed)
			if !ok {
				t.Fatalf("Rerun(%v) returned ok=false", c.argv)
			}
			if got := cmd.String(); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}
