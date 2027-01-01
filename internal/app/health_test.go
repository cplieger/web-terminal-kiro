package app

import (
	"os"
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

// Each thing that can be wrong has an alert or is named here, and each figure that an alert reads
// is one that the app has.
func TestTheAlertsReadWhatTheAppHas(t *testing.T) {
	all := terminalapp.Codes(Codes)
	if err := all.Validate(); err != nil {
		t.Fatal(err)
	}
	// The page says these three, and a tab opens all the same.
	terminalapptest.CheckAlerts(t, "../../alerts/promql.yaml", "../../docs/monitoring.md", all, codeToolsMissing, codeFolderNotKept, health.DataReachWide().Name)
	rules, err := os.ReadFile("../../alerts/promql.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(rules), "senechal_kiro_") != strings.Count(string(rules), "senechal_kiro_condition{code") {
		t.Error("an alert reads another figure than senechal_kiro_condition")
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
