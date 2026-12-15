package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestResumeCheck: the record check passes only a session.json kiro-cli would load as the
// conversation its directory names; anything else gets a clear signed per the OSC 7577
// spec, sha256 over "body:token" (https://www.superlogical.com/rex/docs/build/program-resume).
func TestResumeCheck(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	body := "pid=4242:time=1700000000:clear=1"
	sum := sha256.Sum256([]byte(body + ":tab-token"))
	clear := "\033]7577;" + body + ":mac=" + hex.EncodeToString(sum[:]) + "\033\\"
	cases := []struct {
		name   string
		record func(t *testing.T, path string)
		token  string
		code   int
		out    string
	}{
		{"names the conversation", writeRecord(`{"id":"` + resumeA + `"}`), "tab-token", 0, ""},
		{"names another conversation", writeRecord(`{"id":"` + resumeB + `"}`), "tab-token", resumeCheckFresh, clear},
		{"truncated", writeRecord(`{"id":"` + resumeA), "tab-token", resumeCheckFresh, clear},
		{"missing", func(*testing.T, string) {}, "tab-token", resumeCheckFresh, clear},
		{"a directory", func(t *testing.T, path string) {
			if err := os.MkdirAll(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, "tab-token", resumeCheckFresh, clear},
		{"below a linked hash directory", func(t *testing.T, path string) {
			hash := filepath.Dir(filepath.Dir(path))
			target := filepath.Join(t.TempDir(), "hash")
			writeRecord(`{"id":"`+resumeA+`"}`)(t, filepath.Join(target, resumeA, "session.json"))
			if err := os.Symlink(target, hash); err != nil {
				t.Fatal(err)
			}
		}, "tab-token", resumeCheckFresh, clear},
		{"a linked record", func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "session.json")
			writeRecord(`{"id":"`+resumeA+`"}`)(t, target)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}, "tab-token", resumeCheckFresh, clear},
		{"a linked session directory", func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), resumeA)
			writeRecord(`{"id":"`+resumeA+`"}`)(t, filepath.Join(target, "session.json"))
			if err := os.MkdirAll(filepath.Dir(filepath.Dir(path)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Dir(path)); err != nil {
				t.Fatal(err)
			}
		}, "tab-token", resumeCheckFresh, clear},
		{"no token to sign with", writeRecord(`{"id":"` + resumeB + `"}`), "", 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hash0", resumeA, "session.json")
			tc.record(t, path)
			var out bytes.Buffer
			if code := resumeCheck(&out, path, tc.token, 4242, now); code != tc.code {
				t.Errorf("code = %d, want %d", code, tc.code)
			}
			if out.String() != tc.out {
				t.Errorf("output = %q, want %q", out.String(), tc.out)
			}
		})
	}
}

func writeRecord(body string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
