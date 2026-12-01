package main

import (
	"slices"
	"strings"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// kiroResume is the kiro-cli conversation an OSC 7577 record names.
type kiroResume struct {
	id    string
	cloud bool
}

const (
	// kiroCloudFlag selects a remote conversation; without it kiro-cli first looks for a
	// local record, then lists sessions to find the id.
	kiroCloudFlag  = "--cloud"
	kiroResumeFlag = "--resume-id"
)

// kiroConversation reads the conversation r names. Only the two argv shapes kiro-cli
// reports are accepted (tui.js TPr and RPr): `kiro-cli chat --agent-engine=v3 --resume-id
// <id>` with a validKiroResumeID id, and the same with --cloud before --resume-id and a
// validKiroCloudID id. Any other record, or none, names no conversation.
func kiroConversation(r *terminal.ProgramResume) (kiroResume, bool) {
	if r == nil {
		return kiroResume{}, false
	}
	argv := r.Argv
	head := []string{"kiro-cli", "chat", "--agent-engine=v3"}
	if len(argv) < len(head) || !slices.Equal(argv[:len(head)], head) {
		return kiroResume{}, false
	}
	rest := argv[len(head):]
	cloud := len(rest) == 3 && rest[0] == kiroCloudFlag
	if cloud {
		rest = rest[1:]
	}
	if len(rest) != 2 || rest[0] != kiroResumeFlag {
		return kiroResume{}, false
	}
	valid := validKiroResumeID
	if cloud {
		valid = validKiroCloudID
	}
	if !valid(rest[1]) {
		return kiroResume{}, false
	}
	return kiroResume{id: rest[1], cloud: cloud}, true
}

// args is the resume tail appended to a tab's command cmd: --resume-id <id>, after --cloud
// for a remote conversation unless cmd already carries it.
func (k kiroResume) args(cmd []string) []string {
	if k.cloud && !slices.Contains(cmd, kiroCloudFlag) {
		return []string{kiroCloudFlag, kiroResumeFlag, k.id}
	}
	return []string{kiroResumeFlag, k.id}
}

// validKiroResumeID is the shape kiro-cli gives a local conversation: "sess_" plus a
// canonical UUID, 41 bytes, within the engine's 64-byte alias bound.
func validKiroResumeID(id string) bool {
	rest, ok := strings.CutPrefix(id, "sess_")
	return ok && validCanonicalUUID(rest)
}

// validKiroCloudID is a remote conversation's id, and so every shape a conversation id
// takes. kiro-cli keeps the id the remote server returns verbatim (tui.js Xbn) and itself
// accepts one with or without "sess_" (tui.js Cfe).
func validKiroCloudID(id string) bool {
	return validKiroResumeID(id) || validCanonicalUUID(id)
}

func validCanonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !isHexDigit(c) {
				return false
			}
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
