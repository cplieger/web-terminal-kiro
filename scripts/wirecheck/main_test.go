package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
	"github.com/cplieger/web-terminal-kiro/internal/testchild"
)

// gatePackage is the gate's package path as the Dockerfile spells it, in the
// `go build` step and nowhere else (see TestDockerfileBuildsTheGateInsteadOfGoRun).
const gatePackage = "./scripts/wirecheck"

// subprocessEnv re-enters the test binary AS the gate, so the process-level exit
// codes can be observed without shelling out to `go build`. See
// TestGateProcessReadsTheManifestFlagTheDockerfilePasses.
const subprocessEnv = "WIRECHECK_RUN_AS_GATE"

func TestMain(m *testing.M) {
	if os.Getenv(subprocessEnv) == "1" {
		main() // flag.Parse reads the -manifest flag the parent passed
		return
	}
	os.Exit(m.Run())
}

// dockerfileUnderTest returns the Dockerfile text the parity tests scan.
// WIRECHECK_DOCKERFILE overrides the path so these assertions can be red-checked
// against a MUTATED /tmp copy -- the repo's established red-check discipline
// (tests/shell's `ENTRYPOINT=/tmp/mut.sh`), and the only safe one here: editing
// the real Dockerfile in place races a live code-review pipeline that may be
// writing to it.
func dockerfileUnderTest(t *testing.T) string {
	t.Helper()
	path := os.Getenv("WIRECHECK_DOCKERFILE")
	if path == "" {
		path = filepath.Join("..", "..", "Dockerfile")
	}
	b, err := os.ReadFile(path) // #nosec G304 -- test-only red-check seam
	if err != nil {
		t.Fatalf("read Dockerfile %s: %v", path, err)
	}
	return string(b)
}

// TestDockerfileInvokesTheGate pins the gate's only execution site. run()'s
// verdict is worthless if nothing runs it: a stage restructure that drops OR
// COMMENTS OUT the RUN leaves this package compiling and every test green
// while an incompatible Go/TS pair ships and refuses every session at first
// connect (close 4002) behind a green /healthz.
func TestDockerfileInvokesTheGate(t *testing.T) {
	// One LIVE line must build the gate and then invoke the BUILT binary
	// with the manifest flag. A whole-file substring sweep would pass on a
	// commented-out RUN, since the prose block above it already mentions
	// scripts/wirecheck. Requiring the whole build-then-invoke shape on ONE
	// uncommented logical line also proves the manifest flag is still
	// attached to the gate invocation rather than surviving somewhere else.
	if !slices.ContainsFunc(dockerfileLogicalLines(dockerfileUnderTest(t)), lineInvokesTheGate) {
		t.Error("Dockerfile has no un-commented `go build -o <path> ./scripts/wirecheck " +
			"&& <path> -manifest ...` line; the " +
			"wire-floor gate is not invoked (deleted OR commented out), so an incompatible " +
			"Go/TS pair would build clean and refuse every session with close 4002 at runtime")
	}
}

// TestDockerfileBuildsTheGateInsteadOfGoRun pins the exit-status half of the
// gate's contract in the Dockerfile's invocation: `go run` reports 1 for any non-zero
// program exit, which would merge exit 2 ("fix the gate, do NOT bump a pin") into
// exit 1 ("move a pin"), and no other assertion here sees that one-word edit.
func TestDockerfileBuildsTheGateInsteadOfGoRun(t *testing.T) {
	lines := dockerfileLogicalLines(dockerfileUnderTest(t))
	if i := slices.IndexFunc(lines, lineRunsTheGateUnbuilt); i >= 0 {
		t.Errorf("Dockerfile runs the wire-floor gate via `go run %s`: %q\n"+
			"`go run` collapses the gate's exit 2 (gate broken, fix the extraction) and exit 1 "+
			"(genuine wire incompatibility, move a pin) into its own status 1, so the "+
			"machine-readable distinction is lost. Build the gate and invoke the binary instead.",
			gatePackage, lines[i])
	}
}

// shellSegment strips a logical line's leading `RUN` and the `--` instruction
// flags right after it, so the command that follows can be anchored at the start
// of its `&&` segment (the gate's build is the first command of its RUN). No
// shell word is skipped, so `echo go build ...` keeps its echo at the anchor.
func shellSegment(seg string) string {
	trimmed := strings.TrimSpace(seg)
	fields := strings.Fields(trimmed)
	if len(fields) == 0 || fields[0] != "RUN" {
		return trimmed
	}
	fields = fields[1:]
	for len(fields) > 0 && strings.HasPrefix(fields[0], "--") {
		fields = fields[1:]
	}
	return strings.Join(fields, " ")
}

// lineRunsTheGateUnbuilt reports whether one LOGICAL Dockerfile line executes the
// gate through `go run` rather than as a built binary. Anchored at an `&&` segment
// start (past any RUN instruction flags, see shellSegment) for the same reason as
// lineInvokesTheGate: the prose above the RUN mentions the package, and an
// `echo go run …` is not an execution.
func lineRunsTheGateUnbuilt(line string) bool {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "#") {
		return false
	}
	for seg := range strings.SplitSeq(trimmed, "&&") {
		if strings.HasPrefix(shellSegment(seg), "go run "+gatePackage) {
			return true
		}
	}
	return false
}

// gateBuildOutput finds the `go build -o <path> ./scripts/wirecheck` segment of a
// split logical line and returns the output path and the segment's index (-1 and
// "" when the line does not build the gate). Only that exact five-field form at
// the segment start matches, so inert data such as `echo go build ...` does not.
func gateBuildOutput(segments []string) (string, int) {
	for i, seg := range segments {
		fields := strings.Fields(shellSegment(seg))
		if len(fields) != 5 {
			continue
		}
		if fields[0] != "go" || fields[1] != "build" || fields[2] != "-o" || fields[4] != gatePackage {
			continue
		}
		return fields[3], i
	}
	return "", -1
}

// gateFlagsPresent reports whether an invocation segment carries a client-side
// declaration for the gate: `-manifest` as an exact field followed by a value.
// A bare trailing `-manifest` or a `-manifest-backup path` leaves the gate with
// nothing to parse (exit 2 on every build), so neither counts.
func gateFlagsPresent(seg string) bool {
	fields := strings.Fields(seg)
	// The field after the flag must be a VALUE, not another flag: a bare
	// `-manifest` followed by another flag leaves the gate with no path, so it
	// exits 2 and checks no floor -- the same never-reports-a-violation state the
	// bare and -foo-backup shapes are rejected for. No gate value legitimately
	// starts with '-'.
	hasValued := func(flag string) bool {
		for i, field := range fields {
			if field == flag && i+1 < len(fields) && !strings.HasPrefix(fields[i+1], "-") {
				return true
			}
		}
		return false
	}
	return hasValued("-manifest")
}

// lineInvokesTheGate reports whether one LOGICAL Dockerfile line (see
// dockerfileLogicalLines) builds the wire-floor gate and then runs the built
// binary with a client-side declaration (gateFlagsPresent), in that order. The
// executable must start an `&&` segment: a substring test would count
// `echo /tmp/.../wirecheck` as an invocation. A `||` anywhere on the line is
// refused, because it runs the gate but discards its verdict.
func lineInvokesTheGate(line string) bool {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "#") {
		return false // a commented-out invocation is not an invocation
	}
	if strings.Contains(trimmed, "||") {
		// A swallowed verdict is not a gate: `<gate> ... || true` runs the
		// check and then exits 0 on an incompatible pair.
		return false
	}
	segments := strings.Split(trimmed, "&&")
	bin, built := gateBuildOutput(segments)
	if bin == "" {
		return false // nothing built the gate on this line
	}
	for i := built + 1; i < len(segments); i++ {
		seg := strings.TrimSpace(segments[i])
		if !strings.HasPrefix(seg, bin+" ") || !gateFlagsPresent(seg) {
			continue
		}
		// From the build segment onward a `;`, `|` or `&` is refused, so the build
		// and the gate stay standalone commands of the `&&` chain (a masked build
		// status runs a stale or absent binary); an earlier segment may carry a `;`.
		// The scan is conservative: it refuses any `&` left after the `&&` split,
		// a background operator or not, since `&` applies to the whole AND-list
		// (`<gate> && true & echo done` backgrounds the gate too).
		rest := segments[built:]
		if strings.ContainsAny(strings.Join(rest, "&&"), ";|") ||
			strings.Contains(strings.Join(rest, ""), "&") {
			return false
		}
		return true
	}
	return false
}

// dockerfileLogicalLines folds each backslash-continued line into the single
// LOGICAL line a shell executes. Scanning PHYSICAL lines is what let the
// recognizer's `||` refusal be bypassed, and this Dockerfile is the shape that
// makes it reachable: the gate is the last link of a seven-line `RUN … \` chain,
// so appending `|| true` on one further continuation line leaves the gate's own
// physical line untouched, matches it, and swallows the verdict with this file's
// only parity test still green.
func dockerfileLogicalLines(dockerfile string) []string {
	var (
		logical []string
		b       strings.Builder
	)
	for line := range strings.SplitSeq(dockerfile, "\n") {
		trimmed := strings.TrimSpace(line)
		if head, continued := strings.CutSuffix(trimmed, `\`); continued {
			b.WriteString(strings.TrimSpace(head))
			b.WriteByte(' ')
			continue
		}
		b.WriteString(trimmed)
		logical = append(logical, b.String())
		b.Reset()
	}
	if b.Len() > 0 {
		logical = append(logical, b.String())
	}
	return logical
}

// TestLineInvokesTheGate_rejectsInertForms pins the recognizer itself, which is
// what makes TestDockerfileInvokesTheGate's verdict mean "the gate runs" rather
// than "the gate's name appears somewhere". Each negative is a shape that leaves
// the text intact while the build stops executing it.
func TestLineInvokesTheGate_rejectsInertForms(t *testing.T) {
	const (
		manifest = `-manifest static-src/node_modules/@cplieger/web-terminal-engine/wire-compatibility.json`
		bin      = "/tmp/wirecheck-bin/wirecheck"
		build    = "go build -o " + bin + " " + gatePackage
	)
	live := "    " + build + " && " + bin + " " + manifest
	cases := map[string]struct {
		line string
		want bool
	}{
		"the live Dockerfile form":                       {live, true},
		"echoed, so never executed":                      {"    " + build + " && echo " + bin + " " + manifest, false},
		"quoted into a no-op builtin":                    {"    " + build + " && : '" + bin + " " + manifest + "'", false},
		"commented out":                                  {"#    " + build + " && " + bin + " " + manifest, false},
		"invoked with no client-side declaration at all": {"    " + build + " && " + bin, false},
		// A bare `-manifest` with no path, and an unrelated flag that merely
		// CONTAINS the text: both leave the gate with nothing to parse, so it exits
		// 2 and checks no floor. A substring test accepted both as a declaration.
		"a bare -manifest with no path":   {"    " + build + " && " + bin + " -manifest", false},
		"an unrelated -manifest-ish flag": {"    " + build + ` && ` + bin + " -manifest-backup /tmp/x.json", false},
		// The same shape moved one word away from the end: the name is present and
		// a field follows it, but that "value" is the next FLAG, so the gate exits
		// 2 without checking a floor.
		"a -manifest whose value is the next flag": {"    " + build + ` && ` + bin + ` -manifest -other /tmp/x.json`, false},
		"prose mentioning the gate":                {"# public Go API inside scripts/wirecheck (no source scraping)", false},
		// The gate must be BUILT and then RUN. `go run` still gates the pair but
		// reports its own status 1 for the gate's exit 2, so the "fix the gate, do
		// not bump a pin" signal is lost; TestDockerfileBuildsTheGateInsteadOfGoRun
		// is the assertion that names that regression, and the recognizer must not
		// accept it either.
		"go run instead of build-then-invoke": {"    go run " + gatePackage + " " + manifest, false},
		// Built but never invoked: `go build` alone exits 0 for any wire pairing.
		"built but not invoked": {"    " + build, false},
		// Invoked but never built: the path is stale at best, absent at worst, so
		// the step's verdict is not this repo's gate.
		"invoked but not built":        {"    " + bin + " " + manifest, false},
		"a different package is built": {"    go build -o " + bin + " ./scripts/other && " + bin + " " + manifest, false},
		// The binary that runs must be the one just built; a stale path in the
		// invocation would gate against whatever happens to sit there.
		"a different binary is invoked": {"    " + build + " && /usr/local/bin/wirecheck " + manifest, false},
		"verdict swallowed by || true":  {live + " || true", false},
		"verdict discarded by ; true":   {live + " ; true", false},
		// A pipeline's exit status is the LAST command's, and a backgrounded gate
		// is never waited for: both leave the invocation textually intact while
		// the build stops acting on its verdict.
		"verdict piped away": {live + " | tee /dev/null", false},
		"gate backgrounded":  {live + " &", false},
		// `& wait` is the shape a trailing-character test accepts: the gate is
		// backgrounded and the step then waits, but `wait` reports 0 here, so an
		// incompatible pair builds clean with this file's parity test still green.
		"gate backgrounded then masked by wait": {live + " & wait", false},
		// `&` applies to the whole AND-list, so a `&` ending a LATER segment
		// backgrounds the gate as well, without appearing in the gate's segment.
		"a chain backgrounded by a trailing & on a later segment": {live + " && true &", false},
		// ...and an `&` INTERIOR to a later segment backgrounds the AND-list just
		// the same: `A && B & C` parses as `(A && B) & C`, so the gate's verdict is
		// never waited for even though the ampersand is neither in the gate's
		// segment nor at the end of the line.
		"a chain backgrounded by an interior & on a later segment": {live + " && true & echo done", false},
		// The build's own status must not be discarded either: a failed build
		// followed by an invocation of an absent path is a different failure than
		// the one this step exists to report.
		"the build's status discarded by a trailing ;": {
			"    " + build + " ; " + bin + " " + manifest, false,
		},
		"the live chained form": {
			`RUN --mount=type=cache,target=/root/go/pkg/mod ENGINE_PKG=static-src/node_modules/@cplieger/web-terminal-engine && ` + build + " && " + bin + " " + manifest, true,
		},
		"a chain whose verdict is swallowed": {
			`RUN --mount=type=cache,target=/root/go/pkg/mod ENGINE_PKG=x && ` + build + " && " + bin + " " + manifest + ` || true`, false,
		},
		"a chain whose verdict is discarded by a trailing ;": {
			`RUN ENGINE_PKG=x && ` + build + " && " + bin + " " + manifest + ` ; true`, false,
		},
		// The live shape: the gate is the FIRST command in its RUN, so the build
		// shares a segment with the RUN's cache/tmpfs mounts and is only visible
		// once those instruction flags are stripped (shellSegment).
		"the live RUN-with-mounts shape": {
			`RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build --mount=type=tmpfs,target=/tmp/wirecheck-bin ` +
				build + " && " + bin + " " + manifest, true,
		},
		// ...and stripping them must not make an echoed build look live: the
		// anchor moves past the RUN flags only, never past a shell word.
		"a RUN-with-mounts shape whose build is echoed": {
			`RUN --mount=type=tmpfs,target=/tmp/wirecheck-bin echo ` + build + " && " + bin + " " + manifest, false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := lineInvokesTheGate(tc.line); got != tc.want {
				t.Errorf("lineInvokesTheGate(%q) = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}

// TestLineRunsTheGateUnbuilt pins the `go run` detector, so
// TestDockerfileBuildsTheGateInsteadOfGoRun means "the step executes the gate
// through go run" rather than "the words appear somewhere".
func TestLineRunsTheGateUnbuilt(t *testing.T) {
	const manifest = `-manifest static-src/node_modules/@cplieger/web-terminal-engine/wire-compatibility.json`
	cases := map[string]struct {
		line string
		want bool
	}{
		"go run with the manifest flag": {"    go run " + gatePackage + " " + manifest, true},
		"go run at the end of a chain":  {"RUN ENGINE_PKG=x && go run " + gatePackage + " " + manifest, true},
		// Reverting the live step is now a one-word edit INSIDE the RUN's own
		// segment (the gate is its first command), so the detector has to see past
		// the instruction flags or the regression it exists to name goes unreported.
		"go run as the RUN's first command, behind its mounts": {
			"RUN --mount=type=cache,target=/root/.cache/go-build go run " + gatePackage +
				" " + manifest, true,
		},
		"the live build-then-invoke form": {
			"    go build -o /tmp/wirecheck-bin/wirecheck " + gatePackage +
				" && /tmp/wirecheck-bin/wirecheck " + manifest, false,
		},
		"commented out":                     {"#    go run " + gatePackage + " " + manifest, false},
		"prose mentioning it":               {"# never `go run ./scripts/wirecheck`: the exit code collapses", false},
		"go run of an unrelated package":    {`    go run "github.com/cplieger/toolbelt/v3/cmd/toolcatalog@v3.0.0" verify`, false},
		"echoed rather than executed":       {"    echo go run " + gatePackage, false},
		"go build of the gate is not a run": {"    go build -o /tmp/x " + gatePackage, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := lineRunsTheGateUnbuilt(tc.line); got != tc.want {
				t.Errorf("lineRunsTheGateUnbuilt(%q) = %v, want %v", tc.line, got, tc.want)
			}
		})
	}
}

// TestRun_delegatesToTheEngineRule pins that run routes the engine's verdict
// without inverting or swallowing it, in both directions and at the inclusive
// minimums on both sides; the engine owns the rule's own table.
func TestRun_delegatesToTheEngineRule(t *testing.T) {
	cases := map[string]struct {
		clientRev, clientMinServer int
		wantCompatible             bool
	}{
		"current pairing":                    {terminal.WireProtocolVersion, terminal.MinSupportedClientWireVersion, true},
		"client exactly at the server floor": {terminal.MinSupportedClientWireVersion, terminal.MinSupportedClientWireVersion, true},
		"client below the server floor":      {terminal.MinSupportedClientWireVersion - 1, terminal.MinSupportedClientWireVersion, false},
		"client demands a newer server":      {terminal.WireProtocolVersion, terminal.WireProtocolVersion + 1, false},
		"client demands exactly this server": {terminal.WireProtocolVersion, terminal.WireProtocolVersion, true},
		"future client revision is accepted": {terminal.WireProtocolVersion + 3, terminal.MinSupportedClientWireVersion, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.clientRev, tc.clientMinServer, &stdout, &stderr)
			engineSaysCompatible := terminal.WirePairIncompatibility(terminal.WirePair{
				Server: terminal.WireEnd{Rev: terminal.WireProtocolVersion, MinPeer: terminal.MinSupportedClientWireVersion},
				Client: terminal.WireEnd{Rev: tc.clientRev, MinPeer: tc.clientMinServer},
			}) == ""
			if engineSaysCompatible != tc.wantCompatible {
				t.Fatalf("engine verdict for (%d,%d) = compatible:%v, test expected %v; the engine's rule changed and this table is stale",
					tc.clientRev, tc.clientMinServer, engineSaysCompatible, tc.wantCompatible)
			}
			if gateCompatible := code == 0; gateCompatible != engineSaysCompatible {
				t.Errorf("run(%d,%d) exit %d (compatible:%v) but the engine says compatible:%v; the gate does not follow the engine's rule",
					tc.clientRev, tc.clientMinServer, code, gateCompatible, engineSaysCompatible)
			}
			// An incompatible pairing must be refused as a FLOOR violation (exit
			// 1), which after the usage guard's removal is the only non-zero code
			// run() can return -- so this assertion now pins that run() has not
			// grown a second refusal path in front of the engine's rule.
			if !tc.wantCompatible && code != 1 {
				t.Errorf("run(%d,%d) = %d, want exit 1; an incompatible pairing must fail on the engine's floor rule, not on a guard of run's own (this case no longer tests the rule)",
					tc.clientRev, tc.clientMinServer, code)
			}
		})
	}
}

// TestRun_failureNamesBothPins keeps the remediation useful: the engine's
// reason says WHICH half is behind, and this repo must add which pin to move
// (build-layout knowledge the engine deliberately does not carry).
func TestRun_failureNamesBothPins(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(terminal.WireProtocolVersion, terminal.WireProtocolVersion+1, &stdout, &stderr); code != 1 {
		t.Fatalf("run() = %d, want exit 1 for a violated floor", code)
	}
	out := stderr.String()
	for _, want := range []string{"go.mod", "Dockerfile ARG", "static-src/package.json"} {
		if !strings.Contains(out, want) {
			t.Errorf("stderr = %q, want it to name the %q pin", out, want)
		}
	}
}

// TestRun_exitCodeContract pins the exit codes and output streams of run (0
// compatible, 1 floor violated), which the image build observes because the
// Dockerfile invokes the built binary. TestRun_delegatesToTheEngineRule checks
// only the verdict. Client values come from the engine's exported constants, so
// the cases follow a floor raise.
func TestRun_exitCodeContract(t *testing.T) {
	cases := []struct {
		name            string
		clientRev       int
		clientMinServer int
		wantCode        int
		wantStdout      string // "" = stdout must stay empty
		wantStderr      string // "" = stderr must stay empty
	}{
		{
			name:            "compatible pairing exits 0 and reports ok on stdout",
			clientRev:       terminal.WireProtocolVersion,
			clientMinServer: terminal.WireProtocolVersion,
			wantCode:        0,
			wantStdout:      "wirecheck ok:",
		},
		{
			name:            "violated floor exits 1 with the mismatch on stderr",
			clientRev:       terminal.WireProtocolVersion,
			clientMinServer: terminal.WireProtocolVersion + 1, // client demands a newer server than go.mod pins
			wantCode:        1,
			wantStderr:      "ERROR wire-floor-mismatch:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(tc.clientRev, tc.clientMinServer, &stdout, &stderr)
			if got != tc.wantCode {
				t.Errorf("run(%d, %d) = %d, want exit code %d (the build gate fails on any non-zero; the distinct codes are this program's own contract)",
					tc.clientRev, tc.clientMinServer, got, tc.wantCode)
			}
			if tc.wantStdout == "" {
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want empty on a non-zero exit", stdout.String())
				}
			} else if !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Errorf("stdout = %q, want it to contain %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr == "" {
				if stderr.Len() != 0 {
					t.Errorf("stderr = %q, want empty on success", stderr.String())
				}
			} else if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

// TestDockerfileLogicalLines_foldsAContinuedChain pins the joiner the parity scan
// depends on. The gate is the last link of a multi-line `RUN … \` chain, so a
// `|| true` appended on one FURTHER continuation line must be seen as part of the
// same logical command; scanning physical lines reported exactly that fragment as
// a live invocation, because the gate's own line carried no `||`.
func TestDockerfileLogicalLines_foldsAContinuedChain(t *testing.T) {
	const manifest = `-manifest static-src/node_modules/@cplieger/web-terminal-engine/wire-compatibility.json`
	live := "RUN --mount=type=cache,target=/root/go/pkg/mod \\\n" +
		"    --mount=type=tmpfs,target=/tmp/wirecheck-bin \\\n" +
		"    go build -o /tmp/wirecheck-bin/wirecheck " + gatePackage + " && \\\n" +
		"    /tmp/wirecheck-bin/wirecheck " + manifest + "\n"
	swallowed := strings.TrimSuffix(live, "\n") + " \\\n    || true\n"

	invoked := func(dockerfile string) bool {
		return slices.ContainsFunc(dockerfileLogicalLines(dockerfile), lineInvokesTheGate)
	}
	if !invoked(live) {
		t.Errorf("the live continued-chain shape is not recognized as an invocation; logical lines = %q", dockerfileLogicalLines(live))
	}
	if invoked(swallowed) {
		t.Errorf("a verdict swallowed by a continuation-line `|| true` was recognized as a live gate; logical lines = %q", dockerfileLogicalLines(swallowed))
	}
}

// TestReadManifest pins the parse's own contract: a usable pairing, or a refusal
// saying the gate cannot read the client's declaration (which the caller turns
// into exit 2, "fix the gate, do not bump a pin", never a floor verdict).
func TestReadManifest(t *testing.T) {
	const good = `{"schemaVersion":1,"generatedBy":"web/src/wire-manifest.ts",` +
		`"wireCompatibility":{"protocolVersion":4,"minimumServerProtocolVersion":3,"incompatibleCloseCode":4002}}`
	cases := map[string]struct {
		content       string // "" = do not create the file at all
		wantOK        bool
		wantRev       int
		wantMinServer int
		// A fragment naming WHY the manifest is unusable. The wording now comes
		// from the engine's decoder (terminal.ReadWireManifest) rather than from
		// this gate, since the engine owns the format; what this gate still owns —
		// and what the second assertion below pins — is that every one of these
		// carries the usage line telling the reader not to bump a pin.
		wantStderrNames string
	}{
		"the engine's published shape": {
			content: good, wantOK: true, wantRev: 4, wantMinServer: 3,
		},
		// Unknown-schema is the case the engine's own manifest declares
		// schemaVersion FOR: the format moved ahead of this gate, so the gate is
		// behind and no pin should move.
		"a newer schema is refused rather than guessed at": {
			content:         `{"schemaVersion":2,"wireCompatibility":{"protocolVersion":9,"minimumServerProtocolVersion":9}}`,
			wantStderrNames: "manifest declares 2",
		},
		"a schemaVersion-less document is refused": {
			content:         `{"wireCompatibility":{"protocolVersion":4,"minimumServerProtocolVersion":3}}`,
			wantStderrNames: "manifest declares 0",
		},
		// The silent-empty-capture failure the `${VAR:?}` guards existed for: a
		// renamed or absent field must not read as revision 0 and reach the
		// engine's comparator.
		"a manifest with no usable revisions is refused": {
			content:         `{"schemaVersion":1,"wireCompatibility":{}}`,
			wantStderrNames: "no usable revisions",
		},
		"a non-JSON document is refused": {
			content:         "export const WIRE_PROTOCOL_VERSION = 4;\n",
			wantStderrNames: "parse wire-compatibility manifest",
		},
		"an absent manifest is refused": {
			wantStderrNames: "cannot read the engine's wire-compatibility manifest",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wire-compatibility.json")
			if tc.content != "" {
				if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
					t.Fatalf("write manifest fixture: %v", err)
				}
			}
			var stderr bytes.Buffer
			rev, minServer, ok := readManifest(path, &stderr)
			if ok != tc.wantOK {
				t.Fatalf("readManifest ok = %v, want %v (stderr %q)", ok, tc.wantOK, stderr.String())
			}
			if !tc.wantOK {
				if !strings.Contains(stderr.String(), tc.wantStderrNames) {
					t.Errorf("stderr = %q, want it to name %q; \"fix the gate\" is only actionable when it says what could not be read",
						stderr.String(), tc.wantStderrNames)
				}
				if !strings.Contains(stderr.String(), usageErrMsg) {
					t.Errorf("stderr = %q, want it to carry the usage line so the reader is told not to bump a pin", stderr.String())
				}
				return
			}
			if rev != tc.wantRev || minServer != tc.wantMinServer {
				t.Errorf("readManifest = (%d, %d), want (%d, %d)", rev, minServer, tc.wantRev, tc.wantMinServer)
			}
		})
	}
}

// TestReadManifest_readsTheVendoredEngineArtifact closes the loop the Dockerfile
// step depends on: the manifest the image build actually points the gate at must
// parse, and the pairing it declares must be the one the engine's Go constants
// agree with. A shape change in the published artifact (a renamed field, a bumped
// schemaVersion) would otherwise surface only as an exit-2 image build.
func TestReadManifest_readsTheVendoredEngineArtifact(t *testing.T) {
	const vendored = "../../static-src/node_modules/@cplieger/web-terminal-engine/wire-compatibility.json"
	if _, err := os.Stat(vendored); err != nil {
		t.Skip("vendored engine artifact absent (no npm install here); the image build reads it")
	}
	var stderr bytes.Buffer
	rev, minServer, ok := readManifest(vendored, &stderr)
	if !ok {
		t.Fatalf("readManifest(%s) refused the vendored artifact: %s", vendored, stderr.String())
	}
	if code := run(rev, minServer, &bytes.Buffer{}, &stderr); code != 0 {
		t.Errorf("the vendored engine artifact's declared pairing (client rev %d, min server %d) fails the gate: exit %d, %s",
			rev, minServer, code, stderr.String())
	}
}

// TestGateProcessReadsTheManifestFlagTheDockerfilePasses runs the gate as a
// subprocess (TestMain honours WIRECHECK_RUN_AS_GATE) with the Dockerfile's own
// `-manifest` flag and pins that the PROCESS exits with the gate's code, which no
// in-process test can see. The compatible case catches a swapped field mapping:
// the engine's numbers are asymmetric (rev 4, min client 3), so a swap turns a
// green build into exit 1.
func TestGateProcessReadsTheManifestFlagTheDockerfilePasses(t *testing.T) {
	writeManifest := func(t *testing.T, rev, minServer int) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "wire-compatibility.json")
		body := fmt.Sprintf(`{"schemaVersion":1,"generatedBy":"web/src/wire-manifest.ts",`+
			`"wireCompatibility":{"protocolVersion":%d,"minimumServerProtocolVersion":%d,`+
			`"incompatibleCloseCode":4002}}`, rev, minServer)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		return path
	}

	cases := map[string]struct {
		// manifest builds the -manifest argument; the last case points at a path
		// that was never written, the unreadable-extraction shape.
		manifest func(*testing.T) string
		wantCode int
		wantOut  string
	}{
		"the vendored artifact's own declared pairing": {
			manifest: func(t *testing.T) string {
				return writeManifest(t, terminal.WireProtocolVersion, terminal.MinSupportedClientWireVersion)
			},
			wantCode: 0,
			wantOut:  "wirecheck ok:",
		},
		"a client artifact whose floor the Go half is below": {
			manifest: func(t *testing.T) string {
				return writeManifest(t, terminal.WireProtocolVersion+2, terminal.WireProtocolVersion+2)
			},
			wantCode: 1,
			wantOut:  "ERROR wire-floor-mismatch:",
		},
		"a manifest the gate cannot read": {
			manifest: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "never-written.json")
			},
			wantCode: 2,
			wantOut:  usageErrMsg,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// #nosec G204 -- os.Args[0] is this test binary; no external input.
			cmd := exec.Command(os.Args[0], "-manifest="+tc.manifest(t))
			cmd.Env = testchild.Env(subprocessEnv + "=1")
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if err != nil && !errors.As(err, &exitErr) {
				t.Fatalf("run gate subprocess: %v (output %q)", err, out)
			}
			if got := cmd.ProcessState.ExitCode(); got != tc.wantCode {
				t.Errorf("gate process exit = %d, want %d (output %q); -manifest is the ONLY form the Dockerfile passes, so this is the verdict the image build reads", got, tc.wantCode, out)
			}
			if !strings.Contains(string(out), tc.wantOut) {
				t.Errorf("gate output = %q, want it to contain %q", out, tc.wantOut)
			}
		})
	}
}

// TestGateHelpIsNotReportedAsABrokenGate pins that -h exits 0 with no
// broken-gate line, while an unparseable command line exits 2 with the "fix the
// gate, do not bump a pin" line. flag.ExitOnError also exits 0 for -h, so the
// line's presence is the assertion.
func TestGateHelpIsNotReportedAsABrokenGate(t *testing.T) {
	cases := map[string]struct {
		arg          string
		wantCode     int
		wantUsageErr bool
	}{
		"a help request":  {arg: "-h", wantCode: 0, wantUsageErr: false},
		"an unknown flag": {arg: "-no-such-flag=1", wantCode: 2, wantUsageErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// #nosec G204 -- os.Args[0] is this test binary; no external input.
			cmd := exec.Command(os.Args[0], tc.arg)
			cmd.Env = testchild.Env(subprocessEnv + "=1")
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if err != nil && !errors.As(err, &exitErr) {
				t.Fatalf("run gate subprocess: %v (output %q)", err, out)
			}
			if got := cmd.ProcessState.ExitCode(); got != tc.wantCode {
				t.Errorf("gate process exit for %q = %d, want %d (output %q)", tc.arg, got, tc.wantCode, out)
			}
			if got := strings.Contains(string(out), usageErrMsg); got != tc.wantUsageErr {
				t.Errorf("gate output for %q contains the broken-gate line = %t, want %t (output %q); -h must not accuse the gate of being broken, and a parse error must say so", tc.arg, got, tc.wantUsageErr, out)
			}
		})
	}
}

// TestGateRequiresTheManifestFlag pins the requirement main's own comment claims
// needs no separate check: -manifest is REQUIRED, so a bare invocation must exit
// 2 with the broken-gate line, never 0. Today that holds only because an absent
// flag reaches terminal.ReadWireManifest as "" and fails to open; a defaulted
// flag path or an early exit on the empty value would silently un-require it,
// and no other test invokes the gate process without the flag.
func TestGateRequiresTheManifestFlag(t *testing.T) {
	// #nosec G204 -- os.Args[0] is this test binary; no external input.
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), subprocessEnv+"=1")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("run gate subprocess: %v (output %q)", err, out)
	}
	if got := cmd.ProcessState.ExitCode(); got != 2 {
		t.Errorf("gate process with no flags exit = %d, want 2 (output %q); an invocation with no client-side declaration checks no floor and must say the gate is broken", got, out)
	}
	if !strings.Contains(string(out), usageErrMsg) {
		t.Errorf("gate output = %q, want the broken-gate usage line so the reader is told not to bump a pin", out)
	}
	if !strings.Contains(string(out), "cannot read the engine's wire-compatibility manifest") {
		t.Errorf("gate output = %q, want it to name what could not be read", out)
	}
}
