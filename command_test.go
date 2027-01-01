package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestCommand_unknownWords(t *testing.T) {
	for _, args := range [][]string{{"backup"}, {"sentinel-made-up"}, {"health", "now"}, {"--help"}, {""}} {
		var out, said strings.Builder
		if code := command(args, &out, &said); code != 2 || out.Len() > 0 || !strings.Contains(said.String(), "web-terminal-kiro [health | version]") || strings.Contains(said.String(), "sentinel") {
			t.Errorf("%q ends with %d and says %q, want 2 and the words there are", args, code, said.String())
		}
	}
}

// The image gets its version after it was built and tested, in a variable of the container. A tab
// does not inherit it: a program that is built there reads the same variable.
func TestVersion_isTheOneOfTheImage(t *testing.T) {
	const asked = "TEST_ASKS_THE_VERSION"
	if os.Getenv(asked) != "" {
		if _, inherited := os.LookupEnv("BUILD_VERSION"); inherited {
			os.Exit(3)
		}
		os.Exit(command([]string{"version"}, os.Stdout, os.Stderr))
	}
	for given, want := range map[string]string{"v0.0.1-made-up": "v0.0.1-made-up\n", "": "dev\n"} {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		c.Env = append(os.Environ(), asked+"=1", "BUILD_VERSION="+given)
		if said, err := c.Output(); err != nil || string(said) != want {
			t.Errorf("with BUILD_VERSION=%q it says %q (%v), want %q", given, said, err, want)
		}
	}
}
