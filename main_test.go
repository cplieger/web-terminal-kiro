package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	kit "github.com/cplieger/web-terminal-engine/terminalapp/terminalapptest"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "senechal-kiro-")
	if err == nil {
		binary, err = kit.Build(dir)
	}
	if err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// standIn is a kiro-cli that is signed in, says how it was started, runs what $HOME/says holds,
// as a report of its conversation, and repeats what is typed.
const standIn = `#!/bin/sh
case $1 in
whoami) exit 0 ;;
chat)
	shift
	echo "with[$*]"
	echo "in[$(basename "$(pwd -P)")]"
	[ ! -f "$HOME/says" ] || . "$HOME/says"
	exec cat
	;;
esac
exit 1
`

// at is an app with a kiro-cli of the test's own at home. The tools stay off: nothing says
// where they are.
func at(t *testing.T, dir, script string, env ...string) *kit.Home {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "kiro-cli"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return kit.New(t, binary, append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + dir, "KIRO_CLI_TOOLS_DIR=", "KIRO_CLI_VERSION="}, env...)...)
}

var all = []string{"view", "screen", "tabs", "commands", "settings"}

func opened(t *testing.T, env ...string) (h *kit.Home, key string) {
	t.Helper()
	h = at(t, t.TempDir(), standIn, env...)
	h.Start()
	h.SetUp()
	return h, h.Key("everything", all...)
}

func kiroSettings(change func(kit.Object)) kit.Object {
	o := kit.Object{"folder": os.TempDir(), "flags": "", "high_throughput": false, "sandbox": false}
	change(o)
	return o
}

// A new tab starts kiro-cli by the settings of that moment.
func TestATabStartsKiroByTheSettings(t *testing.T) {
	h, key := opened(t)
	h.Dial(h.Open(key), key).Shows("with[]")
	folder := t.TempDir()
	h.Save("/settings/kiro", key, kiroSettings(func(o kit.Object) { o["folder"], o["flags"] = folder, "--effort high" }))
	id := h.Open(key)
	h.Dial(id, key).Shows("with[--effort high]")
	h.Dial(id, key).Shows("in[" + filepath.Base(folder) + "]")
	if log := h.Stop(); strings.Contains(log, "--effort") {
		t.Errorf("the log has the flags, which can hold a secret:\n%s", log)
	}
}

func TestAFolderThatCannotBeUsedIsRefused(t *testing.T) {
	h, key := opened(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, folder := range map[string]string{"a missing one": file + "s", "a file": file, "below a file": file + "/x", "a relative one": "tmp", "none": ""} {
		t.Run(name, func(t *testing.T) {
			status, answer := h.Try("PUT", "/settings/kiro", key, kit.Object{"value": kiroSettings(func(o kit.Object) { o["folder"] = folder })}, "If-Match", h.Tag("/settings/kiro", key))
			if status != 400 || !strings.Contains(string(answer), `"folder_not_there"`) {
				t.Errorf("the save answers %d %s, want 400 with folder_not_there", status, answer)
			}
		})
	}
}

// Flags of kiro-cli can allow it everything, and the catalog says what is downloaded and run. A
// key that may only change settings changes neither, and may change the rest.
func TestWhatRunsCommandsAsksForThatRight(t *testing.T) {
	h, key := opened(t)
	some := h.Key("settings", "view", "settings")
	kiro := kit.Object{"value": kiroSettings(func(o kit.Object) { o["flags"] = "--trust-all-tools" })}
	h.Refused(403, "right_missing", "PUT", "/settings/kiro", some, kiro, "If-Match", h.Tag("/settings/kiro", some))
	h.Refused(403, "auth_right_required", "PUT", "/settings/kiro", h.Key("commands", "view", "commands"), kiro, "If-Match", h.Tag("/settings/kiro", key))
	h.Call(200, "PUT", "/settings/kiro", key, kiro, nil, "If-Match", h.Tag("/settings/kiro", key))
	day := 24 * 60 * 60 * 1000
	tools := func(url string, every int) kit.Object {
		return kit.Object{"value": kit.Object{"catalog_url": url, "refresh_every_ms": every}, "secrets": kit.Object{"github_token": "sentinel-made-up"}}
	}
	h.Refused(403, "right_missing", "PUT", "/settings/tools", some, tools("https://example.com/catalog.json", day), "If-Match", h.Tag("/settings/tools", some))
	h.Call(200, "PUT", "/settings/tools", some, tools("", 2*day), nil, "If-Match", h.Tag("/settings/tools", some))
	h.Call(200, "PUT", "/settings/tools", key, tools("https://example.com/catalog.json", day), nil, "If-Match", h.Tag("/settings/tools", key))
	if status, answer := h.Try("PUT", "/settings/tools", key, tools("https://127.0.0.1/catalog.json", day), "If-Match", h.Tag("/settings/tools", key)); status != 400 || !strings.Contains(string(answer), `"code":"catalog_url_not_usable"`) {
		t.Errorf("an address that the tools never ask answers %d %s", status, answer)
	}
	if _, answer := h.Try("GET", "/settings/tools", key, nil); !strings.Contains(string(answer), `"github_token":"usable"`) || strings.Contains(string(answer), "sentinel") {
		t.Errorf("the section answers %s, want the token named and not told", answer)
	}
	if log := h.Stop(); strings.Contains(log, "sentinel-made-up") {
		t.Errorf("the log has the token:\n%s", log)
	}
}

// An update meets a Kiro that was used here before, with settings that this version does not
// know, such as a sandbox. Kiro starts by none that nobody has looked at.
func TestAKiroThatWasUsedHereWaitsForTheSettings(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".kiro", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := at(t, home, standIn)
	h.Start()
	h.SetUp()
	key := h.Key("everything", all...)
	var refused struct{ Code, Reason string }
	open := func() int {
		status, answer := h.Try("POST", "/terminals", key, kit.Object{"id": kit.NewID()})
		_ = json.Unmarshal(answer, &refused)
		return status
	}
	if status := open(); status != 503 || refused.Reason != "settings" {
		t.Errorf("a tab answers %d %+v before somebody has looked at the settings", status, refused)
	}
	if waits := confirm(h); !slices.Contains(waits, "trusts") {
		t.Errorf("the settings say that %v wait", waits)
	}
	h.Eventually(func() bool { return open() == 201 })
}

// confirm says that the settings are right, as a person on the page does. It answers what waited
// for that.
func confirm(h *kit.Home) (waits []string) {
	var sections struct {
		Tag   string
		Waits []string
	}
	h.Call(200, "GET", "/settings/sections", "", nil, &sections)
	h.Call(204, "POST", "/settings/confirm", "", nil, nil, "If-Match", `"`+sections.Tag+`"`)
	return sections.Waits
}

// After an update a stored value can be one that this version does not take. Then nobody has said
// how Kiro starts, so no tab does, and the page says which section to look at.
func TestASettingThatNoLongerCountsStartsNoKiro(t *testing.T) {
	h := at(t, t.TempDir(), standIn)
	h.Start()
	secret := h.SetUp()
	key := h.Key("everything", all...)
	h.Save("/settings/kiro", key, kiroSettings(func(o kit.Object) { o["flags"] = "--effort high" }))
	kept := h.Open(key)
	h.Stop()
	h.Spoil("senechal_kiro", `update settings_sections set body = replace(body, '"sandbox":false', '"sandbox":"later"') where name = 'kiro'`)
	h.Start()
	h.Refused(503, "terminals_restoring", "POST", "/terminals", key, kit.Object{"id": kit.NewID()})
	var status struct{ Conditions []struct{ Code, ID string } }
	h.Call(200, "GET", "/status", key, nil, &status)
	if !slices.Contains(status.Conditions, struct{ Code, ID string }{"settings_invalid", "kiro"}) {
		t.Errorf("the status says %+v", status.Conditions)
	}
	h.Save("/settings/kiro", key, kiroSettings(func(kit.Object) {}))
	// The flags and the sandbox were among it, so somebody also has to say that they are right.
	var list struct {
		Terminals []struct{ ID string }
		Why       string `json:"not_ready_reason"`
	}
	h.Call(200, "GET", "/terminals/all", key, nil, &list)
	if len(list.Terminals) != 0 || list.Why != "settings" {
		t.Errorf("before somebody has looked at the settings the list is %+v", list)
	}
	h.Refused(503, "terminals_restoring", "POST", "/terminals", key, kit.Object{"id": kit.NewID()})
	h.SignIn(secret)
	confirm(h)
	h.Eventually(func() bool {
		status, _ := h.Try("POST", "/terminals", key, kit.Object{"id": kit.NewID()})
		return status == 201
	})
	h.Eventually(func() bool { return slices.Contains(h.Terminals(key), kept) })
}

// Without its key file, or with that of another installation, the app starts all the same, also
// where a token is stored. It takes no new secret: that would open with the wrong file alone.
func TestWithoutTheRightKeyFileNoSecretIsTaken(t *testing.T) {
	h, key := opened(t)
	value := kit.Object{"catalog_url": "", "refresh_every_ms": 0}
	body := kit.Object{"value": value, "secrets": kit.Object{"github_token": "sentinel-made-up"}}
	h.Call(200, "PUT", "/settings/tools", key, body, nil, "If-Match", h.Tag("/settings/tools", key))
	h.Stop()
	other := at(t, t.TempDir(), standIn)
	other.Start()
	other.Stop()
	foreign, err := os.ReadFile(filepath.Join(other.Dir, "keys", "key"))
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"none": nil, "another": foreign, "a damaged one": []byte("no key\n")} {
		file := filepath.Join(h.Dir, "keys", "key")
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if content != nil {
			if err := os.WriteFile(file, content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		h.StartUntil(`"msg":"store.key_file.away"`)
		h.WaitFor(`"msg":"app.service.ready"`)
		h.Refused(503, "secret_without_key", "PUT", "/settings/tools", key, body, "If-Match", h.Tag("/settings/tools", key))
		if _, answer := h.Try("GET", "/settings/tools", key, nil); strings.Contains(string(answer), `"github_token":"usable"`) {
			t.Errorf("with %s the token is called usable: %s", name, answer)
		}
		h.Open(key)
		h.Stop()
	}
}

func TestTheCommandLineTakesABackupBack(t *testing.T) {
	h := at(t, t.TempDir(), standIn)
	h.Start()
	secret := h.SetUp()
	key := h.Key("everything", all...)
	body := kit.Object{"value": kit.Object{"catalog_url": "", "refresh_every_ms": 0}, "secrets": kit.Object{"github_token": "sentinel-made-up"}}
	h.Call(200, "PUT", "/settings/tools", key, body, nil, "If-Match", h.Tag("/settings/tools", key))
	h.TakesABackupBack(key, secret)
	if _, answer := h.Try("GET", "/settings/tools", key, nil); !strings.Contains(string(answer), `"github_token":"usable"`) {
		t.Errorf("the token did not come through the restore: %s", answer)
	}
}

const conversation = "sess_47400f57-1c2d-4e5f-8a9b-00000000000a"

// report has a stand-in say which conversation it holds, as kiro-cli does (OSC 7577,
// https://www.superlogical.com/rex/docs/build/program-resume).
func report(argv ...string) string {
	for i, a := range argv {
		argv[i] = base64.StdEncoding.EncodeToString([]byte(a))
	}
	return `body="pid=$$:time=$(date +%s):argv=` + strings.Join(argv, ",") + `"
mac=$(printf '%s:%s' "$body" "$OSC7577_TOKEN" | sha256sum | cut -c1-64)
printf '\033]7577;%s:mac=%s\033\\' "$body" "$mac"
`
}

type tab struct {
	ID    string `json:"id"`
	Alias string `json:"alias"`
	Title string `json:"title"`
}

func tabs(h *kit.Home, key string) []tab {
	var list struct {
		Terminals []tab `json:"terminals"`
	}
	h.Call(200, "GET", "/terminals/all", key, nil, &list)
	return list.Terminals
}

// The tabs come back after a restart in their order, and the one that held a conversation goes
// on with it, under the address that names it and with its title.
func TestTheTabsComeBackWithTheirConversations(t *testing.T) {
	dir := t.TempDir()
	h := at(t, dir, standIn)
	h.Start() // before any conversation, as on the first day
	h.SetUp()
	key := h.Key("everything", all...)
	record := filepath.Join(dir, ".kiro", "sessions", "hash0", conversation)
	if err := os.MkdirAll(record, 0o700); err != nil {
		t.Fatal(err)
	}
	says := filepath.Join(dir, "says")
	lock := filepath.Join(record, ".lock")
	for file, text := range map[string]string{
		filepath.Join(record, "session.json"): `{"id":"` + conversation + `","title":"A plan for the garden"}`,
		lock:                                  `{"pid":4194303,"started_at":"2020-01-01T00:00:00Z"}`,
		says:                                  report("kiro-cli", "chat", "--agent-engine=v3", "--resume-id", conversation),
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first := h.Open(key)
	h.Eventually(func() bool { return tabs(h, key)[0] == tab{first, conversation, "A plan for the garden"} })
	if err := os.Remove(says); err != nil {
		t.Fatal(err)
	}
	second := h.Open(key)
	h.Stop()

	h.Start()
	h.Eventually(func() bool { return len(tabs(h, key)) == 2 })
	got := tabs(h, key)
	if got[0].ID != first || got[0].Alias != conversation || got[1].ID != second || got[1].Alias == conversation {
		t.Errorf("the tabs %+v came back, want %s with its conversation and then %s", got, first, second)
	}
	h.Dial(got[0].ID, key).Shows("with[--agent-engine=v3 --resume-id " + conversation + "]")
	h.Dial(got[1].ID, key).Shows("with[]")
	h.Eventually(func() bool { return tabs(h, key)[0].Title == "A plan for the garden" })
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Errorf("the lock of a Kiro that runs no more is still there: %v", err)
	}
}

// While kiro-cli is not installed no tab starts, and everybody hears why: the page, a program,
// and the check of the container. The server itself is ready, so that somebody can sign in.
func TestWithoutKiroNoTabStartsAndTheServerSaysWhy(t *testing.T) {
	root := t.TempDir()
	h := at(t, t.TempDir(), standIn, "KIRO_CLI_TOOLS_DIR="+root, "KIRO_CLI_VERSION=0.0.1", "KIRO_CLI_SHA256="+strings.Repeat("0123456789abcdef", 4),
		"KIRO_CLI_SHA256_ARM64="+strings.Repeat("0123456789abcdef", 4), "HTTPS_PROXY=http://127.0.0.1:1")
	h.Start()
	h.SetUp()
	key := h.Key("everything", all...)
	status, answer := h.Try("POST", "/terminals", key, kit.Object{"id": kit.NewID()})
	if status != 503 || !strings.Contains(string(answer), "kiro-cli install") {
		t.Errorf("a new tab answers %d %s, want 503 with the reason", status, answer)
	}
	var kiro struct {
		Ready  bool
		Reason string
	}
	h.Call(200, "GET", "/kiro", key, nil, &kiro)
	if kiro.Ready || !strings.HasPrefix(kiro.Reason, "kiro-cli install") {
		t.Errorf("GET /kiro says %+v", kiro)
	}
	status, answer2 := h.Get(h.Ops + "/healthz")
	for _, want := range []string{`"status":"unhealthy"`, `"kiro-cli install`, `"tools":`, `"sandbox":"off"`} {
		if status != 503 || !strings.Contains(answer2, want) {
			t.Errorf("/healthz answers %d %s, want 503 with %s", status, answer2, want)
		}
	}
	if status, answer := h.Get(h.Ops + "/readyz"); status != 200 {
		t.Errorf("/readyz answers %d %s, want 200", status, answer)
	}
	if h.Command("health").Run() == nil {
		t.Error("the container's check passes")
	}
}

// A sandbox that cannot run here is no reason to run without one: a tab finds a bwrap that
// refuses, and /healthz says so.
func TestASandboxThatCannotRunIsNoFreePass(t *testing.T) {
	h, key := opened(t)
	h.Save("/settings/kiro", key, kiroSettings(func(o kit.Object) { o["sandbox"] = true }))
	h.Eventually(func() bool {
		_, answer := h.Get(h.Ops + "/healthz")
		return strings.Contains(answer, `"sandbox":"unavailable"`)
	})
	says := "printf 'path[%s]\\n' \"$PATH\"\n"
	if err := os.WriteFile(filepath.Join(homeOf(h), "says"), []byte(says), 0o600); err != nil {
		t.Fatal(err)
	}
	h.Eventually(func() bool {
		status, _ := h.Try("POST", "/terminals", key, kit.Object{"id": kit.NewID()})
		return status == 201
	})
	h.Dial(tabs(h, key)[0].ID, key).Shows("path[/opt/senechal-kiro/sandbox/unavailable:")
}

func homeOf(h *kit.Home) string {
	for _, v := range h.Env {
		if dir, ok := strings.CutPrefix(v, "HOME="); ok {
			return dir
		}
	}
	return ""
}

// A compose file of today still starts the app. The log names what counts for nothing now, and
// never a value of it.
func TestAnOldComposeFileStartsTheApp(t *testing.T) {
	h, _ := opened(t, "KIRO_CLI_CHAT_ARGS=--sentinel-made-up", "KIRO_CLI_SANDBOX=nonsense", "MAX_SESSIONS=x")
	log := h.Stop()
	if !strings.Contains(log, `"msg":"app.env.not_read"`) || !strings.Contains(log, `"KIRO_CLI_CHAT_ARGS","KIRO_CLI_SANDBOX","MAX_SESSIONS"`) || strings.Contains(log, "sentinel-made-up") {
		t.Errorf("the log:\n%s", log)
	}
}

// A kiro-cli that ends at once is the sign of a broken one. The log says so and where to look.
func TestAKiroThatEndsAtOnceIsInTheLog(t *testing.T) {
	h := at(t, t.TempDir(), "#!/bin/sh\n[ \"$1\" = whoami ] || exit 3\n")
	h.Start()
	h.SetUp()
	h.Open(h.Key("everything", all...))
	h.WaitFor(`"msg":"kiro.tab.ended_early"`)
}

// Neither of these variables is set by the app: with one of the first a kiro-cli reports no
// conversation (tui.js 3.8.0 `QPr`), so that no tab would come back, and the last silences it.
func TestATabGetsNoVariableThatStopsKiro(t *testing.T) {
	h, key := opened(t, "KIRO_HOME=") // whoever runs this test can have one
	says := `for v in KIRO_HOME KIRO_TEST_SESSIONS_ROOT KIRO_KAS_ENDPOINT KIRO_KAS_CONTROL_PLANE_ENDPOINT KIRO_KAS_REGION KIRO_DISABLE_SOUND; do eval "[ -z \"\$$v\" ] || echo set-$v"; done
echo "updates[$KIRO_NO_AUTO_UPDATE]"
`
	if err := os.WriteFile(filepath.Join(homeOf(h), "says"), []byte(says), 0o600); err != nil {
		t.Fatal(err)
	}
	h.Save("/settings/kiro", key, kiroSettings(func(o kit.Object) { o["high_throughput"], o["sandbox"] = true, true }))
	h.Eventually(func() bool {
		status, _ := h.Try("POST", "/terminals", key, kit.Object{"id": kit.NewID()})
		return status == 201
	})
	s := h.Dial(tabs(h, key)[0].ID, key)
	if seen := s.Shows("updates[1]"); strings.Contains(seen, "set-") {
		t.Errorf("a tab has %q", seen)
	}
}

// The image links this program to the names of a tone player and of a clipboard tool, and
// kiro-cli finds both by them.
func TestTheProgramAnswersToTheNamesOfTheImage(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"xclip", "paplay"} {
		if err := os.Symlink(binary, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	h, key := opened(t)
	says := `echo copied | "` + bin + `/xclip" -selection clipboard; echo "copy[$?]"
"` + bin + `/paplay" /tmp/kiro-tone-ab12/chime.wav; echo "tone[$?]"
"` + bin + `/paplay" --volume=1 2>/dev/null; echo "other[$?]"
`
	if err := os.WriteFile(filepath.Join(homeOf(h), "says"), []byte(says), 0o600); err != nil {
		t.Fatal(err)
	}
	s := h.Dial(h.Open(key), key)
	s.Shows("copy[0]")
	h.Dial(tabs(h, key)[0].ID, key).Shows("tone[0]")
	h.Dial(tabs(h, key)[0].ID, key).Shows("other[2]")

	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"xclip", "paplay"} {
		if link := "ln -s /app/senechal-kiro /usr/bin/" + name; !strings.Contains(string(raw), link) {
			t.Errorf("the image has no %q", link)
		}
	}
}

// Any other word would start a second server on the same data.
func TestAnUnknownWordStartsNoServer(t *testing.T) {
	h := at(t, t.TempDir(), standIn)
	out, err := h.Command("sentinel-made-up").CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.HasPrefix(string(out), "usage: senechal-kiro ") || strings.Contains(string(out), "sentinel") {
		t.Errorf("it answers %v with %q, want 2 and the usage alone", err, out)
	}
}

// On the day the file with the settings is damaged, its owner still gets in.
func TestADamagedFileLeavesTheSignIn(t *testing.T) {
	h := at(t, t.TempDir(), standIn)
	h.Start()
	secret := h.SetUp()
	h.OutlivesADamagedFile(h.Key("everything", all...), secret)
}
