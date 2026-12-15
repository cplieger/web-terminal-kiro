package main

import (
	"slices"
	"strings"

	"github.com/cplieger/go/kirocli"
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
	kiroEngineFlag = "--agent-engine=v3"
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
	head := []string{"kiro-cli", "chat", kiroEngineFlag}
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

// argv is cmd, a sessionCommand argv, resuming k. The saved record decides the
// conversation, its source and its agent engine, so a configured chat option that picks
// any of them, or runs an action instead of the chat, is dropped. k's options go after the rest, ahead of any "--".
func (k kiroResume) argv(cmd []string) []string {
	opts, rest := chatOptionsWithout(cmd[chatArgsAt:], pickConversation, pickSource, pickEngine, pickAction)
	opts = append(opts, kiroEngineFlag)
	if k.cloud {
		opts = append(opts, kiroCloudFlag)
	}
	opts = append(opts, kiroResumeFlag, k.id)
	return slices.Concat(cmd[:chatArgsAt], opts, rest)
}

// freshArgv is cmd, a sessionCommand argv, for a restored tab that opens a fresh chat: the
// restore found no conversation to resume, so a configured option that picks one is dropped.
func freshArgv(cmd []string) []string {
	opts, rest := chatOptionsWithout(cmd[chatArgsAt:], pickConversation, pickAction)
	return slices.Concat(cmd[:chatArgsAt], opts, rest)
}

// chatPick is what a kiro-cli chat option decides for a restored tab; the zero
// value decides nothing.
type chatPick uint8

const (
	pickConversation chatPick = iota + 1
	pickSource
	pickEngine
	// pickAction runs a standalone action, such as a listing or a deletion, instead of a chat.
	pickAction
)

type chatOption struct {
	pick  chatPick
	value bool // takes a value, inline after "=" or as the next argument
}

// chatLongOptions and chatShortOptions are, from kiro-cli 3.8.0's `chat --help` and its
// TUI option table (tui.js Pyn, where --list is --resume-picker), every option that picks
// a conversation, source or engine or runs an action, and every one that takes a value, so
// a value is never read as an option. An option missing here is kept as value-less.
var (
	chatLongOptions = map[string]chatOption{
		"--resume":         {pick: pickConversation},
		kiroResumeFlag:     {pick: pickConversation, value: true},
		"--resume-picker":  {pick: pickConversation},
		"--list":           {pick: pickConversation},
		"--sessions":       {pick: pickConversation},
		kiroCloudFlag:      {pick: pickSource},
		"--repo":           {pick: pickSource, value: true},
		"--agent-engine":   {pick: pickEngine, value: true},
		"--v2":             {pick: pickEngine},
		"--v3":             {pick: pickEngine},
		"--legacy-ui":      {pick: pickEngine},
		"--classic":        {pick: pickEngine},
		"--agent":          {value: true},
		"--model":          {value: true},
		"--effort":         {value: true},
		"--trust-tools":    {value: true},
		"--list-sessions":  {pick: pickAction},
		"--all-cwds":       {pick: pickAction},
		"--list-models":    {pick: pickAction},
		"--format":         {pick: pickAction, value: true},
		"--delete-session": {pick: pickAction, value: true},
		"--session-source": {pick: pickAction, value: true},
		"--output-format":  {value: true},
		"--wrap":           {value: true},
		"--mode":           {value: true},
	}
	chatShortOptions = map[byte]chatOption{
		'r': {pick: pickConversation},
		'l': {pick: pickAction},
		'f': {pick: pickAction, value: true},
		'd': {pick: pickAction, value: true},
		'w': {value: true},
	}
)

// chatOptionsWithout splits chat, kiro-cli chat arguments, at the "--" that ends its options
// (rest starts with it) and drops from opts every option, with its value, that makes one of
// drop's picks. A short option is dropped from its group, so "-ra" keeps "-a". As clap
// does, a value-taking option takes the next argument only when that is "-" or does not
// start with "-".
func chatOptionsWithout(chat []string, drop ...chatPick) (opts, rest []string) {
	dropped := func(o chatOption) bool { return slices.Contains(drop, o.pick) }
	takesNext := func(i int) bool {
		return i+1 < len(chat) && (chat[i+1] == "-" || !strings.HasPrefix(chat[i+1], "-"))
	}
	for i := 0; i < len(chat); i++ {
		if chat[i] == "--" {
			return opts, chat[i:]
		}
		kept, o := chatArgWithout(chat[i], dropped)
		if kept != "" {
			opts = append(opts, kept)
		}
		if o.value && takesNext(i) {
			i++
			if !dropped(o) {
				opts = append(opts, chat[i])
			}
		}
	}
	return opts, nil
}

// chatArgWithout is a, one chat argument before "--", without the options dropped reports,
// "" when none is left. o is the option a following value belongs to; an argument that is
// not an option is kept, with the zero o.
func chatArgWithout(a string, dropped func(chatOption) bool) (kept string, o chatOption) {
	switch {
	case strings.HasPrefix(a, "--"):
		name, _, inline := strings.Cut(a, "=")
		o = chatLongOptions[name]
		o.value = o.value && !inline
		if dropped(o) {
			return "", o
		}
		return a, o
	case len(a) > 1 && a[0] == '-':
		return shortGroupWithout(a, dropped)
	default:
		return a, o
	}
}

// shortGroupWithout is group, a short option group such as "-ra" or "-fjson", without the
// options dropped reports, "" when none is left. o is the group's last option, the one a
// following value belongs to: the letters after a value-taking option are its value.
func shortGroupWithout(group string, dropped func(chatOption) bool) (kept string, o chatOption) {
	var b strings.Builder
	for j := 1; j < len(group); j++ {
		o = chatShortOptions[group[j]]
		if o.value {
			if !dropped(o) {
				b.WriteString(group[j:])
			}
			o.value = j == len(group)-1
			break
		}
		if !dropped(o) {
			b.WriteByte(group[j])
		}
	}
	if b.Len() == 0 {
		return "", o
	}
	return "-" + b.String(), o
}

// validKiroResumeID is the shape kiro-cli gives a local conversation: "sess_" plus a
// canonical UUID, 41 bytes, within the engine's 64-byte alias bound.
func validKiroResumeID(id string) bool {
	rest, ok := strings.CutPrefix(id, kirocli.SessionIDPrefix)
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
