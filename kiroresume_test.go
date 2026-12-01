package main

import (
	"slices"
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

const (
	testKiroID   = "sess_0f8fad5b-d9cb-469f-a165-70867728950e"
	testBareUUID = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

func TestKiroConversation(t *testing.T) {
	// The accepted shapes are kiro-cli's own reports (tui.js Ase: TPr and RPr plus the id).
	local := []string{"kiro-cli", "chat", "--agent-engine=v3", "--resume-id", testKiroID}
	cloud := []string{"kiro-cli", "chat", "--agent-engine=v3", "--cloud", "--resume-id", testKiroID}
	upper := "sess_0F8FAD5B-D9CB-469F-A165-70867728950E"
	cases := []struct {
		name string
		rec  *terminal.ProgramResume
		want kiroResume
		ok   bool
	}{
		{"local conversation", &terminal.ProgramResume{Argv: local, Cwd: "/work"}, kiroResume{id: testKiroID}, true},
		{"cloud conversation", &terminal.ProgramResume{Argv: cloud}, kiroResume{id: testKiroID, cloud: true}, true},
		{
			"uppercase hex", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--resume-id", upper}},
			kiroResume{id: upper},
			true,
		},
		{
			"cloud bare UUID", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--cloud", "--resume-id", testBareUUID}},
			kiroResume{id: testBareUUID, cloud: true},
			true,
		},
		{
			"local bare UUID", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--resume-id", testBareUUID}},
			kiroResume{},
			false,
		},
		{
			"cloud bare UUID with a trailing byte",
			&terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--cloud", "--resume-id", testBareUUID + "0"}},
			kiroResume{},
			false,
		},
		{"no record", nil, kiroResume{}, false},
		{"empty argv", &terminal.ProgramResume{}, kiroResume{}, false},
		{"project resume", &terminal.ProgramResume{Argv: []string{"kiro-cli", "kmux", "--resume-id", testKiroID}}, kiroResume{}, false},
		{
			"reordered flags", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--resume-id", testKiroID, "--agent-engine=v3"}},
			kiroResume{},
			false,
		},
		{
			"cloud after the id", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--resume-id", testKiroID, "--cloud"}},
			kiroResume{},
			false,
		},
		{"extra element", &terminal.ProgramResume{Argv: append(slices.Clone(local), "--trust-all-tools")}, kiroResume{}, false},
		{
			"other program", &terminal.ProgramResume{Argv: []string{"/bin/kiro-cli", "chat", "--agent-engine=v3", "--resume-id", testKiroID}},
			kiroResume{},
			false,
		},
		{
			"path in the id", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--resume-id", "../x"}},
			kiroResume{},
			false,
		},
		{"missing id", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--resume-id"}}, kiroResume{}, false},
		{
			"doubled cloud", &terminal.ProgramResume{Argv: []string{"kiro-cli", "chat", "--agent-engine=v3", "--cloud", "--cloud", "--resume-id", testKiroID}},
			kiroResume{},
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := kiroConversation(tc.rec)
			if ok != tc.ok || got != tc.want {
				t.Errorf("kiroConversation = %+v, %v; want %+v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestKiroResumeArgs(t *testing.T) {
	cases := []struct {
		name string
		k    kiroResume
		cmd  []string
		want []string
	}{
		{"local", kiroResume{id: testKiroID}, []string{"sh", "-c", "x", "sh"}, []string{"--resume-id", testKiroID}},
		{"cloud", kiroResume{id: testKiroID, cloud: true}, []string{"sh", "-c", "x", "sh"}, []string{"--cloud", "--resume-id", testKiroID}},
		{
			"cloud already in the command",
			kiroResume{id: testKiroID, cloud: true},
			[]string{"sh", "-c", "x", "sh", "--cloud"},
			[]string{"--resume-id", testKiroID},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.k.args(tc.cmd); !slices.Equal(got, tc.want) {
				t.Errorf("args = %q, want %q", got, tc.want)
			}
		})
	}
}
