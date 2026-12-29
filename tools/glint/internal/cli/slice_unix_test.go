//go:build unix

package cli

import (
	"testing"

	"github.com/Vaspyyy/prism/tools/glint/internal/regfile/pipetest"
)

func TestSliceRefusesFIFO(t *testing.T) {
	isolate(t)
	t.Chdir(t.TempDir())
	pipetest.Pipe(t, "pipe.go")
	pipetest.Returns(t, "--slice on a named pipe", func() {
		out, _, status := runSlice(t, "pipe.go:1")
		if status != 2 || out != "" {
			t.Errorf("got %d %q", status, out)
		}
	})
}
