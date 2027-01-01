package app

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/web-terminal-engine/terminalapp"
	"github.com/cplieger/web-terminal-engine/terminalapp/terminalapptest"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
)

// Each fault has a sentence on the page, and each sentence a fault.
func TestThePageHasASentenceForEachFault(t *testing.T) {
	all := terminalapp.Codes(Codes)
	if err := all.Validate(); err != nil {
		t.Fatal(err)
	}
	var words struct {
		Conditions map[string]string `json:"conditions"`
	}
	file, err := os.ReadFile("../../page/web/words/en.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(file, &words); err != nil {
		t.Fatal(err)
	}
	for _, name := range all.Names() {
		if words.Conditions[name] == "" {
			t.Errorf("the page has no sentence for %s", name)
		}
		delete(words.Conditions, name)
	}
	for name := range words.Conditions {
		t.Errorf("nothing says %s", name)
	}
}

// A new reason of kiro-cli's installation is a fault or an installation under way.
func TestEachReasonOfKiroIsAFaultOrAnInstallation(t *testing.T) {
	for _, reason := range kiro.Reasons() {
		if kiroFaults[reason] == "" && !strings.HasSuffix(reason, "installing") {
			t.Errorf("%q is in no list", reason)
		}
	}
}

// Each figure and each code that a shipped alert reads is one that the app has.
func TestTheAlertsReadWhatTheAppHas(t *testing.T) {
	terminalapptest.SameAlerts(t, "../../alerts/promql.yaml", "../../docs/monitoring.md")
	rules, err := os.ReadFile("../../alerts/promql.yaml")
	if err != nil {
		t.Fatal(err)
	}
	known, seen := terminalapp.Codes(Codes).Names(), 0
	for _, m := range regexp.MustCompile(`senechal_kiro_(\w+)\{code=~?"([^"]+)"\}`).FindAllStringSubmatch(string(rules), -1) {
		if m[1] != "condition" {
			t.Errorf("an alert reads senechal_kiro_%s", m[1])
		}
		for code := range strings.SplitSeq(m[2], "|") {
			seen++
			if !slices.Contains(known, code) {
				t.Errorf("an alert waits for %s, which nothing says", code)
			}
		}
	}
	if seen < 10 || strings.Count(string(rules), "senechal_kiro_") != strings.Count(string(rules), "senechal_kiro_condition{code") {
		t.Errorf("only %d codes were read from the rules", seen)
	}
}

func TestKept(t *testing.T) {
	if kept("/") {
		t.Error("the root of the container counts as a mount")
	}
	if !kept("/proc") || !kept(t.TempDir()+"/absent") {
		t.Error("another disk, or a folder nobody can look at, counts as lost with the container")
	}
}
