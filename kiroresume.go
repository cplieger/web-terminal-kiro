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

// argv is cmd, a sessionCommand argv, resuming k. The saved record decides the source and
// the conversation, so a configured chat flag that picks either is dropped. k's flags go
// after the rest, ahead of any "--" that ends kiro-cli's options.
func (k kiroResume) argv(cmd []string) []string {
	out := slices.Clone(cmd[:chatArgsAt])
	chat := cmd[chatArgsAt:]
	end := len(chat)
	for i := 0; i < len(chat); i++ {
		switch a := chat[i]; {
		case a == "--":
			end = i
			i = len(chat)
		case a == kiroResumeFlag:
			i++
		case strings.HasPrefix(a, kiroResumeFlag+"="), slices.Contains(conversationFlags, a):
		default:
			out = append(out, a)
		}
	}
	if k.cloud {
		out = append(out, kiroCloudFlag)
	}
	out = append(out, kiroResumeFlag, k.id)
	return append(out, chat[end:]...)
}

// conversationFlags are kiro-cli chat's value-less flags that pick a source or a
// conversation; each conflicts with --resume-id or overrides the record's source. A short
// option cluster holding -r is not split: which letters take a value is kiro-cli's table.
var conversationFlags = []string{kiroCloudFlag, "--resume", "-r", "--resume-picker", "--sessions"}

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
