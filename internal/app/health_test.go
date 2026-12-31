package app

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cplieger/web-terminal-engine/terminalapp"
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
