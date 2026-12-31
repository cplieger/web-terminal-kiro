package kiro

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/toolbelt/v3/pin"
)

// TestKiroSettingsRequiresOnlyTheAutoUpdateGate pins the integrity gate this app
// writes itself: app.disableAutoupdates set to true, once, and the only Required
// assertion, so a kiro-cli that could replace its verified binary withholds readiness
// while a failing best-effort setting only warns.
func TestKiroSettingsRequiresOnlyTheAutoUpdateGate(t *testing.T) {
	var required []pin.Assertion
	gates := 0
	for _, a := range kiroSettings() {
		if a.Required {
			required = append(required, a)
		}
		if a.Name == "app.disableAutoupdates" {
			gates++
		}
	}
	want := []string{"settings", "app.disableAutoupdates", "true"}
	if gates != 1 || len(required) != 1 || required[0].Name != "app.disableAutoupdates" || !slices.Equal(required[0].Args, want) {
		t.Errorf("Required assertions = %+v with %d auto-update entries, want exactly one Required %q", required, gates, want)
	}
}

// TestKiroInstallConfigCarriesTheReleaseShape pins the published kiro-cli release's
// facts: a wrong host, archive name, arch token or archive directory breaks every
// fresh install, and nothing else in the suite downloads one.
func TestKiroInstallConfigCarriesTheReleaseShape(t *testing.T) {
	cfg := kiroInstallConfig(&Pins{Version: "2.0.0"})
	wantTokens := map[string]string{"amd64": "x86_64-linux", "arm64": "aarch64-linux"}
	switch {
	case cfg.Name != "kiro-cli":
		t.Errorf("Name = %q, want kiro-cli", cfg.Name)
	case cfg.URLTemplate != "https://desktop-release.q.us-east-1.amazonaws.com/{version}/kirocli-{arch}.zip":
		t.Errorf("URLTemplate = %q, want the desktop-release kirocli-{arch}.zip archive", cfg.URLTemplate)
	case !maps.Equal(cfg.ArchTokens, wantTokens):
		t.Errorf("ArchTokens = %v, want %v", cfg.ArchTokens, wantTokens)
	case cfg.ArtifactDir != "kirocli/bin":
		t.Errorf("ArtifactDir = %q, want kirocli/bin", cfg.ArtifactDir)
	case !slices.Equal(cfg.ProbeArgs, []string{"--version"}):
		t.Errorf("ProbeArgs = %q, want [--version]", cfg.ProbeArgs)
	case !strings.Contains(cfg.Notice, "https://kiro.dev/license/"):
		t.Errorf("Notice = %q, want the licence link", cfg.Notice)
	case cfg.LinkDir != "kiro-cli-bin":
		t.Errorf("LinkDir = %q, want kiro-cli-bin, a dir toolbelt never writes", cfg.LinkDir)
	}
}
