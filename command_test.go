package main

import (
	"strings"
	"testing"
)

func TestCommand_unknownWords(t *testing.T) {
	for _, args := range [][]string{{"backup"}, {"sentinel-made-up"}, {"health", "now"}, {"--help"}, {""}} {
		var said strings.Builder
		if code := command(args, &said); code != 2 || !strings.Contains(said.String(), "web-terminal-kiro [health]") || strings.Contains(said.String(), "sentinel") {
			t.Errorf("%q ends with %d and says %q, want 2 and the words there are", args, code, said.String())
		}
	}
}
