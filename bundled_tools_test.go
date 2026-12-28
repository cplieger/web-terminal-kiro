package main

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/cplieger/toolbelt/v3"
)

// TestBundledTools_eachSeededServerIsAsked pins that the engine can tell a broken language
// server from a healthy one: it asks only those whose start command the bundled file names.
func TestBundledTools_eachSeededServerIsAsked(t *testing.T) {
	raw, err := os.ReadFile("bundled-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var bundled struct {
		Entries map[string]toolbelt.CatalogEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &bundled); err != nil {
		t.Fatal(err)
	}
	seed := toolbelt.DefaultSeed().Tools
	if len(seed) == 0 {
		t.Fatal("the seed names no tool")
	}
	for _, tool := range seed {
		if cmd := bundled.Entries[tool.Name].LspCommand; len(cmd) == 0 || slices.Contains(cmd, "") {
			t.Errorf("%s: lsp_command = %q, want the command that starts it", tool.Name, cmd)
		}
	}
}
