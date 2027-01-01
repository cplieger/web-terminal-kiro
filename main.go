// Command web-terminal-kiro is a web terminal for kiro-cli: a chat in each browser tab, behind
// the sign-in every app of this family has.
//
// SECURITY: this is a remote shell. Whoever may type into a tab runs commands as the user of
// this server.
package main

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/cplieger/web-terminal-engine/terminalapp"
	"github.com/cplieger/web-terminal-engine/v6/osc52copy"
	"github.com/cplieger/web-terminal-kiro/internal/app"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
	"github.com/cplieger/web-terminal-kiro/internal/tone"
)

// version comes with the finished image, which is built and tested before it has one.
var version = terminalapp.BuildVersion()

func main() { os.Exit(run()) }

// run goes by the name this program was started under: the image links it to those of the
// tools that kiro-cli copies and plays a tone with.
func run() int {
	name, args := filepath.Base(os.Args[0]), os.Args[1:]
	switch {
	case slices.Contains(osc52copy.Names(), name):
		return osc52copy.Main(os.Args[0], args, osc52copy.Streams{Stdin: os.Stdin, Stderr: os.Stderr})
	case slices.Contains(tone.Names(), name):
		return tone.Main(args, os.Stderr)
	case kiro.Launching():
		return kiro.Launch(os.Stderr)
	}
	return app.New(version, page()).Run(args, os.Stdout, os.Stderr)
}
