package glint

import (
	"github.com/Vaspyyy/prism/tools/glint/internal/cli"
	"github.com/Vaspyyy/prism/tools/glint/internal/project"
)

// Run runs glint with the given arguments and returns its exit code.
func Run(args []string) int {
	return cli.Run(args)
}

// ProjectSummary detects the project stack label and canonical build/test
// commands for root using glint's fast directory-entry scanner.
func ProjectSummary(root string) (stack, commands string) {
	names, _ := project.Names(root)
	if info := project.Detect(root, names); info != nil {
		stack = info.Label()
	}
	commands = project.Commands(root, names)
	return stack, commands
}
