package app

import (
	"strings"
	"testing"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/web-terminal-engine/terminalapp"
	"github.com/cplieger/web-terminal-engine/terminalapp/terminalapptest"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
)

// A new reason of kiro-cli's installation is a fault or an installation under way.
func TestEachReasonOfKiroIsAFaultOrAnInstallation(t *testing.T) {
	for _, reason := range kiro.Reasons() {
		if kiroFaults[reason] == "" && !strings.HasSuffix(reason, "installing") {
			t.Errorf("%q is in no list", reason)
		}
	}
}

// Each thing that can be wrong has an alert or is named here.
func TestEachFaultHasAnAlert(t *testing.T) {
	all := terminalapp.Codes(Codes)
	if err := all.Validate(); err != nil {
		t.Fatal(err)
	}
	terminalapptest.CheckAlerts(t, "../../alerts", "../../docs/monitoring.md", "senechal_kiro", all, map[string]string{
		codeToolsMissing:            "the page says it, and a tab opens all the same",
		codeFolderNotKept:           "the page says it, and a tab opens all the same",
		health.DataReachWide().Name: "who may use the disk is the operator's choice",
	})
}

func TestKept(t *testing.T) {
	if kept("/") {
		t.Error("the root of the container counts as a mount")
	}
	if !kept("/proc") || !kept(t.TempDir()+"/absent") {
		t.Error("another disk, or a folder nobody can look at, counts as lost with the container")
	}
}
