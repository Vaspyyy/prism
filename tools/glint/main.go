package glint

import (
	"github.com/Vaspyyy/prism/tools/glint/internal/cli"
)

// Run runs glint with the given arguments and returns its exit code.
func Run(args []string) int {
	return cli.Run(args)
}
