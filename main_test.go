package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	args := []string{"first", "--run", "team-42", "--verbose", "second", "--role", "docs", "--quiet"}
	pos, flags := parse(args, "verbose", "quiet")

	if want := []string{"first", "second"}; !slices.Equal(pos, want) {
		t.Errorf("positionals = %q, want %q", pos, want)
	}
	wantFlags := map[string]string{"run": "team-42", "role": "docs", "verbose": "true", "quiet": "true"}
	if !maps.Equal(flags, wantFlags) {
		t.Errorf("flags = %v, want %v", flags, wantFlags)
	}
}

func TestBase64RoundTrip(t *testing.T) {
	for _, input := range []string{"", "hello", "two words\nこんにちは", "\x00\xff"} {
		if got := unb64(b64(input)); got != input {
			t.Errorf("unb64(b64(%q)) = %q", input, got)
		}
	}
}

func TestPayloadID(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"empty", "", "e3b0c44298fc"},
		{"text", "hello", "2cf24dba5fb0"},
		{"trailing newline", "hello\n", "5891b5b522d5"},
		{"binary", "\x00\xff", "06eb7d6a69ee"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := payloadID([]byte(tc.input))
			if got != tc.want {
				t.Errorf("payloadID(%q) = %q, want %q", tc.input, got, tc.want)
			}
			if again := payloadID([]byte(tc.input)); again != got {
				t.Errorf("repeat payloadID(%q) = %q, first call returned %q", tc.input, again, got)
			}
		})
	}
}

func TestResolveTargets(t *testing.T) {
	run := Run{LeadBlock: "block-lead"}
	members := []Member{
		{Role: "builder", Block: "block-builder"},
		{Role: "tests", Block: "block-tests"},
	}
	for _, tc := range []struct {
		name, to, from string
		want           [][2]string
	}{
		{"all-from-member", "all", "builder", [][2]string{{"tests", "block-tests"}}},
		{"all-from-lead", "all", "lead",
			[][2]string{{"builder", "block-builder"}, {"tests", "block-tests"}}},
		{"lead", "lead", "builder", nil},
		{"named", "tests", "builder", [][2]string{{"tests", "block-tests"}}},
		{"unknown", "ghost", "builder", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveTargets(run, members, tc.to, tc.from)
			for _, target := range got {
				if target[1] == run.LeadBlock {
					t.Errorf("role %q targets the lead's block %q", target[0], target[1])
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("targets = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseEdgeCases(t *testing.T) {
	t.Run("equals form", func(t *testing.T) {
		pos, fl := parse([]string{"role", "--brief=do the thing", "--cwd=/tmp"})
		if !slices.Equal(pos, []string{"role"}) {
			t.Errorf("pos = %q, want [role]", pos)
		}
		if fl["brief"] != "do the thing" || fl["cwd"] != "/tmp" {
			t.Errorf("flags = %v", fl)
		}
	})
	t.Run("missing value does not eat the next flag", func(t *testing.T) {
		_, fl := parse([]string{"--brief", "--harness", "codex"})
		if fl["brief"] != "" {
			t.Errorf("brief = %q, want empty", fl["brief"])
		}
		if fl["harness"] != "codex" {
			t.Errorf("harness = %q, want codex", fl["harness"])
		}
	})
	t.Run("end of options", func(t *testing.T) {
		pos, fl := parse([]string{"--from", "lead", "--", "literal", "--not-a-flag"})
		if fl["from"] != "lead" {
			t.Errorf("from = %q, want lead", fl["from"])
		}
		if !slices.Equal(pos, []string{"literal", "--not-a-flag"}) {
			t.Errorf("pos = %q, want [literal --not-a-flag]", pos)
		}
	})
}

func TestValidToken(t *testing.T) {
	// Roles and note keys share the same token syntax.
	for _, v := range []string{"docs", "tests_v2", "a-b-c", "Role1", "schema", "schema_version"} {
		if !validToken(v) {
			t.Errorf("validToken(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"", "schema version", "../etc", "schema/version", "a.b", "a\tb"} {
		if validToken(v) {
			t.Errorf("validToken(%q) = true, want false", v)
		}
	}
}

func TestMaxFrameBytes(t *testing.T) {
	// Must stay under the macOS canonical-mode line limit (1024) with headroom.
	if maxFrameBytes >= 1024 {
		t.Fatalf("maxFrameBytes = %d, must stay under 1024", maxFrameBytes)
	}
}

// TestWithPushLockSerializes proves the lock mutually excludes concurrent
// pushers: each critical section writes "<N>" in two non-atomic steps, so
// without serialization the fragments would interleave into something that
// isn't a clean run of <N> tokens.
func TestWithPushLockSerializes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	r := Run{Run: "lock-test"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.txt")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			withPushLock(r, func() {
				f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
				if err != nil {
					return
				}
				defer f.Close()
				f.WriteString("<")
				time.Sleep(time.Millisecond) // widen the interleave window
				fmt.Fprintf(f, "%d>", n)
			})
		}(i)
	}
	wg.Wait()
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^(<[0-9]+>)+$`).Match(b) {
		t.Errorf("writes interleaved under the lock: %q", b)
	}
}

func TestForkDirs(t *testing.T) {
	for alias, want := range map[string]string{
		"l": "left", "left": "left",
		"r": "right", "right": "right",
		"u": "above", "up": "above",
		"d": "below", "down": "below",
	} {
		if got := forkDirs[alias]; got != want {
			t.Errorf("forkDirs[%q] = %q, want %q", alias, got, want)
		}
	}
}

func TestLaunchArgv(t *testing.T) {
	for _, tc := range []struct {
		harness, approvals, model string
		want                      []string
		wantErr                   bool
	}{
		{"claude", "auto", "", []string{"claude", "--dangerously-skip-permissions", "BRIEF"}, false},
		{"cc", "manual", "", []string{"claude", "BRIEF"}, false},
		{"codex", "auto", "", []string{"codex", "-c", "shell_environment_policy.inherit=all", "--ask-for-approval", "never", "--sandbox", "danger-full-access", "BRIEF"}, false},
		{"codex", "manual", "", []string{"codex", "-c", "shell_environment_policy.inherit=all", "BRIEF"}, false},
		{"opencode", "auto", "", []string{"opencode", "run", "--auto", "BRIEF"}, false},
		{"opencode", "manual", "", []string{"opencode", "--prompt", "BRIEF"}, false},
		{"sh", "auto", "", []string{"bash"}, false},
		{"nope", "auto", "", nil, true},
		{"cc", "auto", "sonnet", []string{"claude", "--dangerously-skip-permissions", "--model", "sonnet", "BRIEF"}, false},
		{"claude", "manual", "opus", []string{"claude", "--model", "opus", "BRIEF"}, false},
		{"codex", "manual", "test-model", []string{"codex", "-c", "shell_environment_policy.inherit=all", "--model", "test-model", "BRIEF"}, false},
		{"opencode", "manual", "unused", []string{"opencode", "--prompt", "BRIEF"}, false},
		{"sh", "auto", "unused", []string{"bash"}, false},
	} {
		t.Run(tc.harness+"/"+tc.approvals+"/"+tc.model, func(t *testing.T) {
			got, err := launchArgv(tc.harness, tc.approvals, "BRIEF", tc.model)
			if tc.wantErr {
				if err == nil {
					t.Errorf("launchArgv(%q): expected error", tc.harness)
				}
				return
			}
			if err != nil {
				t.Errorf("launchArgv(%q): unexpected error %v", tc.harness, err)
				return
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("launchArgv(%q,%q) = %v, want %v", tc.harness, tc.approvals, got, tc.want)
			}
		})
	}
}

// resolveFrom picks a fren's own name: FRENS_ME wins when set; otherwise the
// member whose Block matches the pane ($REX_BLOCK); otherwise "lead". Pure — it
// takes the two env values as arguments and never reads the environment itself.
func TestResolveFrom(t *testing.T) {
	members := []Member{
		{Role: "docs", Block: "block-docs"},
		{Role: "tests", Block: "block-tests"},
	}
	for _, tc := range []struct {
		name, me, block, want string
	}{
		// FRENS_ME wins outright, even when the block points at another member.
		{"frens-me wins over block", "tests", "block-docs", "tests"},
		// FRENS_ME wins even when it names nobody on the roster.
		{"frens-me wins unknown", "ghost", "", "ghost"},
		// no FRENS_ME: fall back to the member owning this pane's block.
		{"block matches member", "", "block-docs", "docs"},
		// no FRENS_ME, block owned by nobody: fall back to the lead.
		{"block matches nobody", "", "block-none", "lead"},
		// neither signal present: fall back to the lead.
		{"empty me and block", "", "", "lead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveFrom(tc.me, tc.block, members); got != tc.want {
				t.Errorf("resolveFrom(%q, %q) = %q, want %q", tc.me, tc.block, got, tc.want)
			}
		})
	}
}

// briefing folds the notes board into a new fren's brief as a TEAM NOTES block,
// and omits the block entirely when the board is empty. (Last run shipped the
// fold untested; this closes that gap.)
func TestBriefingTeamNotes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	r := Run{Run: "notes-fold", Goal: "ship it", Cwd: "/work"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}

	// Empty board: no TEAM NOTES block folded in.
	if got := briefing(r, "tests", "do the thing"); strings.Contains(got, "TEAM NOTES:") {
		t.Errorf("empty board: briefing must not contain TEAM NOTES:\n%s", got)
	}

	// Seed one note: the fold appears with the key and its value.
	saveNotes(r, map[string]Note{
		"schema": {Key: "schema", Value: "v3", From: "lead", At: "now"},
	})
	got := briefing(r, "tests", "do the thing")
	for _, want := range []string{"TEAM NOTES:", "schema", "v3"} {
		if !strings.Contains(got, want) {
			t.Errorf("seeded board: briefing missing %q\n%s", want, got)
		}
	}
}

// seedClaudeTrust marks the fren's cwd trusted in ~/.claude.json. It writes the
// user's real config, so the load-bearing assertion is that it changes ONLY the
// one key and preserves everything else — including a large integer that a
// careless float round-trip would rewrite in exponent form.
func TestSeedClaudeTrust(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	orig := `{"numStartups":5,"bigts":1733000000000,"projects":{"/other":{"hasTrustDialogAccepted":false,"allowedTools":["Bash"]}}}`
	path := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dir, "work")
	seedClaudeTrust(cwd)

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	if !strings.Contains(s, cwd) {
		t.Errorf("cwd key %q missing:\n%s", cwd, s)
	}
	if n := strings.Count(s, `"hasTrustDialogAccepted": true`); n != 1 {
		t.Errorf("want exactly one trusted project (the cwd), got %d:\n%s", n, s)
	}
	// Existing data must survive untouched, and the big integer must not be
	// rewritten as a float/exponent.
	for _, want := range []string{`"hasTrustDialogAccepted": false`, "/other", "allowedTools", "1733000000000", "numStartups"} {
		if !strings.Contains(s, want) {
			t.Errorf("seedClaudeTrust dropped or altered %q:\n%s", want, s)
		}
	}
	// Idempotent, and a missing config is a silent no-op (no panic, no file).
	seedClaudeTrust(cwd)
	t.Setenv("HOME", t.TempDir())
	seedClaudeTrust(cwd)
}

// A brief is stored as a file, not pushed through a frame, so it can exceed the
// push-frame limit.
func TestBriefRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "brief-rt"}
	if err := os.MkdirAll(briefsDir(r), 0o755); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("spec ", 400) + "end" // ~2 KB, well over maxFrameBytes
	if len(long) <= maxFrameBytes {
		t.Fatalf("test brief should exceed the frame limit, is %d", len(long))
	}
	if err := os.WriteFile(briefPath(r, "dev"), []byte(long), 0o644); err != nil {
		t.Fatal(err)
	}
	if gotBrief := readBrief(r, "dev"); gotBrief != long {
		t.Errorf("brief round-trip mismatch: got %d bytes, want %d", len(gotBrief), len(long))
	}
	if gotBrief := readBrief(r, "missing"); gotBrief != "" {
		t.Errorf("missing brief should read empty, got %q", gotBrief)
	}
}

// A message addressed to a role that has not joined yet is held in the pending
// map (to be flushed on join), not dropped.
func TestDrainHoldsMessageForUnjoinedRole(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "hold"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	pending := map[string][]pendingMsg{}
	drainLine(r, nil, pending, map[string]*chunkReasm{}, "say alice bob "+b64("ping"))
	if len(pending["bob"]) != 1 || pending["bob"][0].from != "alice" || pending["bob"][0].msg != "ping" {
		t.Fatalf("message to an unjoined role was not held: %+v", pending)
	}
}

// Exercise the command so NO_COLOR, the roster header, and --tail are checked
// together against the same run files that the hub writes.
func TestChannelPlainSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("NO_COLOR", "1")
	r := Run{Run: "snapshot", Goal: "read the channel"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)
	saveRoster(r, []Member{{Role: "reviewer", Harness: "codex", Status: "done"}})
	channelAppend(r, "lead → all: old message")
	channelAppend(r, "lead → all: newest message")

	output, err := os.CreateTemp(t.TempDir(), "channel")
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = output
	defer func() { os.Stdout = oldStdout }()
	cmdChannel([]string{"--run", r.Run, "--tail", "1"})
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	view := string(raw)
	if strings.Contains(view, "\x1b") || strings.Contains(view, "old message") {
		t.Errorf("plain --tail 1 view contains an escape or an older message: %q", view)
	}
	for _, want := range []string{"reviewer", "codex", "done", "newest message"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q: %q", want, view)
		}
	}
}

func TestRoleColor(t *testing.T) {
	palette := []int{31, 32, 33, 34, 35, 36, 91, 92, 93, 94, 95, 96}
	colors := make(map[int]bool)
	for _, role := range []string{"lead", "dev-scale", "qa", "docs", strings.Repeat("a", 200)} {
		code := roleColor(role)
		if !slices.Contains(palette, code) {
			t.Errorf("roleColor(%q) = %d, outside the role palette", role, code)
		}
		if roleColor(role) != code {
			t.Errorf("roleColor(%q) changed between calls", role)
		}
		colors[code] = true
	}
	if len(colors) < 2 {
		t.Error("all roles received the same colour")
	}
}

// The fake Rex records send/enter pairs as the lines the intake pane would
// receive. No teammate pane, server, or network is needed for the round trip.
func TestPushChunkRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	r := Run{Run: "chunks", HubBlock: "test-hub"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	const rex = `#!/bin/sh
[ "$#" = 4 ] && [ "$2" = "-b" ] && [ "$3" = "test-hub" ] || exit 1
case "$1" in
	send) printf '%s' "$4" >> "$WIRE" ;;
	send-key) [ "$4" = enter ] && printf '\n' >> "$WIRE" ;;
	*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(rex), 0o755); err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(dir, "wire")
	t.Setenv("WIRE", wire)
	t.Setenv("PATH", dir)
	short := "say qa lead " + b64("one frame")
	push(r, short)
	value := strings.Repeat("こんにちは\nchunk ", 125) + "✓"
	push(r, "note qa design "+b64(value))

	raw, err := os.ReadFile(wire)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) < 3 || lines[0] != short {
		t.Fatalf("expected an unchanged short frame and multiple chunks, got %d lines", len(lines))
	}
	chunks := lines[1:]
	var msgID string
	for i, line := range chunks {
		f := strings.Fields(line)
		if len(line) > maxFrameBytes || len(f) != 5 || f[0] != "chunk" {
			t.Fatalf("invalid chunk frame %d (%d bytes): %q", i, len(line), line)
		}
		if i == 0 {
			msgID = f[1]
		}
		if f[1] != msgID || f[2] != strconv.Itoa(i) || f[3] != strconv.Itoa(len(chunks)) {
			t.Fatalf("unexpected chunk header at position %d: %v", i, f[:4])
		}
	}

	// Hold seq 0 back and replay another seq twice. Neither an incomplete
	// message nor a duplicate should cause an early write to the notes board.
	pending := map[string][]pendingMsg{}
	reassembly := map[string]*chunkReasm{}
	for i := len(chunks) - 1; i >= 1; i-- {
		drainLine(r, nil, pending, reassembly, chunks[i])
	}
	drainLine(r, nil, pending, reassembly, chunks[1])
	if _, recorded := loadNotes(r)["design"]; recorded {
		t.Fatal("incomplete note reached the board")
	}
	drainLine(r, nil, pending, reassembly, chunks[0])
	note := loadNotes(r)["design"]
	if note.From != "qa" || note.Value != value {
		t.Fatalf("reassembled note from %q has %d bytes, want qa and %d original bytes", note.From, len(note.Value), len(value))
	}
	if len(reassembly) != 0 {
		t.Fatal("completed message retained in reassembly map")
	}
}

func TestAddRemotePlacement(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	r := Run{Run: "placement", HubBlock: "local-hub", LastBlock: "local-last", Cwd: "/work"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)
	const rex = `#!/bin/sh
case "$1" in
	send) printf '%s' "$4" > "$JOIN_FRAME"; exit $? ;;
	send-key) exit 0 ;;
esac
[ "$1" = "-S" ] && [ "$2" = buildbox ] || exit 1
case "$3" in
	split)
		printf '%s\0' "$@" > "$SPLIT_ARGS"
		echo '{"block_ids":["remote-block"]}' ;;
	*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(rex), 0o755); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "split-args")
	joinFile := filepath.Join(dir, "join-frame")
	t.Setenv("JOIN_FRAME", joinFile)
	t.Setenv("SPLIT_ARGS", argsFile)
	t.Setenv("PATH", dir)
	cmdAdd([]string{"docs", "--run", r.Run, "--harness", "codex", "--host", "buildbox",
		"--model", "model-id", "--account", "/accounts/docs", "--brief", "write the guide"})

	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	for _, pair := range [][2]string{{"-c", "/work"}, {"--env", "CODEX_HOME=/accounts/docs"}, {"--model", "model-id"}} {
		found := false
		for i := 1; i < len(argv); i++ {
			if argv[i-1] == pair[0] && argv[i] == pair[1] {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("remote split missing %q", pair)
		}
	}
	if slices.Contains(argv, "-s") || slices.Contains(argv, "-b") || loadRun(r.Run).LastBlock != r.LastBlock {
		t.Error("remote split used or replaced the local anchor")
	}
	if !strings.Contains(argv[len(argv)-1], "write the guide") || readBrief(r, "docs") != "write the guide" {
		t.Error("brief missing from the remote prompt or the hub's local copy")
	}
	frame, err := os.ReadFile(joinFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(frame) != "join docs codex remote-block" {
		t.Errorf("remote join frame = %q", frame)
	}
}

func TestFormatChannelLine(t *testing.T) {
	const stamp = "[12:34:56] "
	const width = 6
	sgr := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, tc := range []struct {
		name, body, role, want string
	}{
		{"say", "writer → lead: use A → B: retry", "writer", "→ lead  use A → B: retry"},
		{"join", "writer joined (cc) — map A → B", "writer", "joined (cc) — map A → B"},
		{"note", "writer noted schema: A → B", "writer", "noted schema: A → B"},
		{"done", "[done:writer] tests passed", "writer", "✓ done  tests passed"},
		{"opened", "lead opened the team — goal: ship", "lead", "opened the team — goal: ship"},
		{"held", "(held for \"writer\" until it joins)", "", "(held for \"writer\" until it joins)"},
		{"delivered", "(delivered 2 held message(s) to writer)", "", "(delivered 2 held message(s) to writer)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := stamp + tc.body
			plain := formatChannelLine(line, width, false)
			want := fmt.Sprintf("12:34:56  %-*s  %s", width, tc.role, tc.want)
			if plain != want {
				t.Errorf("plain line = %q, want %q", plain, want)
			}
			color := formatChannelLine(line, width, true)
			if got := sgr.ReplaceAllString(color, ""); got != plain {
				t.Errorf("visible coloured text = %q, plain = %q", got, plain)
			}
			if tc.role == "" {
				if !strings.Contains(color, "\x1b[2m"+tc.body) {
					t.Errorf("system note is not dim: %q", color)
				}
			} else if !strings.Contains(color, fmt.Sprintf("\x1b[%dm%s", roleColor(tc.role), tc.role)) {
				t.Errorf("missing role colour for %q: %q", tc.role, color)
			}
		})
	}
}

func TestChunkEvictsOldest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "eviction"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	pending := map[string][]pendingMsg{}
	chunks := map[string]*chunkReasm{}
	for i := 0; i <= maxReasmMsgs; i++ {
		frame := fmt.Sprintf("chunk msg-%d 0 2 %s", i, b64("note qa design "))
		drainLine(r, nil, pending, chunks, frame)
		if i == 0 {
			// Make the first arrival older even on clocks with coarse resolution.
			time.Sleep(time.Millisecond)
		}
	}
	if len(chunks) != maxReasmMsgs || chunks["msg-0"] != nil {
		t.Fatal("oldest unfinished message was not evicted at the in-flight limit")
	}
	log, err := os.ReadFile(channelPath(r))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "msg-0") {
		t.Errorf("channel did not identify the evicted message: %s", log)
	}
}

// TestCompletedChunkSurvivesEviction guards fix 1: a chunked message whose final
// frame has just arrived must be reassembled and delivered, never evicted.
// boundChunks() used to run BEFORE the completeness check, so a just-completed
// message that happened to be the oldest in-flight entry could be silently
// dropped the moment the buffer went over a bound. Both bounds are exercised.
func TestCompletedChunkSurvivesEviction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "spare-completed"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}

	// --- count pressure: more than maxReasmMsgs interleaved streams ----------
	// Open maxReasmMsgs streams that only ever receive seq 0, so they stay in
	// flight, then push one more stream that arrives complete in a single frame.
	// That frame takes the buffer over the count cap, so eviction fires — it must
	// drop nothing, because the just-completed message leaves on its own and the
	// maxReasmMsgs genuinely-in-flight streams are still within the cap.
	pending := map[string][]pendingMsg{}
	chunks := map[string]*chunkReasm{}
	for i := 0; i < maxReasmMsgs; i++ {
		frame := fmt.Sprintf("chunk pending-%02d 0 2 %s", i, b64("note qa design "))
		drainLine(r, nil, pending, chunks, frame)
	}
	if len(chunks) != maxReasmMsgs {
		t.Fatalf("setup: %d streams in flight, want %d", len(chunks), maxReasmMsgs)
	}
	countLine := "note qa count-key " + b64("counted")
	drainLine(r, nil, pending, chunks, "chunk done-count 0 1 "+b64(countLine))
	if got := loadNotes(r)["count-key"].Value; got != "counted" {
		t.Fatalf("completed message dropped under count pressure: note = %q", got)
	}
	if len(chunks) != maxReasmMsgs {
		t.Fatalf("completing a full-buffer message evicted an in-flight stream: %d left, want %d", len(chunks), maxReasmMsgs)
	}

	// --- byte pressure: the just-completed message is the OLDEST entry -------
	// The direct regression. "complete-me" arrives first (oldest), a big filler
	// then takes most of the byte budget, and complete-me's large final frame
	// tips the total over maxReasmBytes. Pre-fix, boundChunks evicted the oldest
	// — complete-me itself — before the completeness check could deliver it.
	pending = map[string][]pendingMsg{}
	chunks = map[string]*chunkReasm{}
	value := strings.Repeat("payload ", 40000) // ~320 KB; its base64 is larger
	full := "note qa big-key " + b64(value)
	head, tail := full[:20], full[20:] // split so the big part lands last
	fillerLen := maxReasmBytes - len(full) + 1
	if fillerLen <= 0 {
		t.Fatalf("test sizing: filler %d bytes (full=%d, cap=%d)", fillerLen, len(full), maxReasmBytes)
	}
	filler := strings.Repeat("x", fillerLen)

	drainLine(r, nil, pending, chunks, "chunk complete-me 0 2 "+b64(head))
	time.Sleep(time.Millisecond) // make complete-me strictly oldest on coarse clocks
	drainLine(r, nil, pending, chunks, "chunk filler 0 2 "+b64(filler))
	drainLine(r, nil, pending, chunks, "chunk complete-me 1 2 "+b64(tail))
	if got := loadNotes(r)["big-key"].Value; got != value {
		t.Fatalf("completed oldest message dropped under byte pressure: got %d bytes, want %d", len(got), len(value))
	}
}

func TestDrainContinuesAfterDeliveryFailure(t *testing.T) {
	previousDelay := deliverDelayDur
	deliverDelayDur = 0 // the fake Rex has no TUI to wait for
	t.Cleanup(func() { deliverDelayDur = previousDelay })
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	r := Run{Run: "delivery"}
	if err := os.MkdirAll(filepath.Join(runDir(r.Run), "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	const rex = `#!/bin/sh
printf '%s %s %s\n' "$1" "$3" "$4" >> "$DELIVERY_LOG"
case "$1/$3" in
	send/closed|send-key/no-enter) echo 'pane unavailable' >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(rex), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls")
	t.Setenv("DELIVERY_LOG", calls)
	t.Setenv("PATH", dir)
	members := []Member{
		{Role: "qa", Block: "sender"},
		{Role: "first", Block: "closed"},
		{Role: "second", Block: "no-enter"},
		{Role: "third", Block: "open"},
	}
	pending := map[string][]pendingMsg{}
	chunks := map[string]*chunkReasm{}
	members = drainLine(r, members, pending, chunks, "say qa all "+b64("still here"))
	members = drainLine(r, members, pending, chunks, "done qa "+b64("ready"))
	drainLine(r, members, pending, chunks, "note lead health "+b64("alive"))

	record, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	var want string
	for _, message := range []string{"still here", "[done] ready"} {
		text := "[frens qa → you] " + message + "\n"
		want += "send closed " + text +
			"send no-enter " + text + "send-key no-enter enter\n" +
			"send open " + text + "send-key open enter\n"
	}
	if string(record) != want {
		t.Errorf("delivery attempts after failures:\n%s\nwant:\n%s", record, want)
	}
	channel, err := os.ReadFile(channelPath(r))
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range []string{"closed", "no-enter"} {
		if n := strings.Count(string(channel), "(delivery to "+block+" failed: "); n != 2 {
			t.Errorf("got %d channel failures for %q, want 2: %s", n, block, channel)
		}
	}
	if got := loadNotes(r)["health"].Value; got != "alive" {
		t.Errorf("next frame was not processed: note = %q", got)
	}
}

func TestSubmitDelay(t *testing.T) {
	base := 150 * time.Millisecond
	// Non-codex harnesses always get the base delay, whatever the length — they
	// ingest a pasted line fast enough that scaling is unneeded.
	for _, h := range []string{"cc", "claude", "opencode", "sh", ""} {
		if got := submitDelay(h, 5000, base); got != base {
			t.Errorf("submitDelay(%q, 5000, base) = %v, want base %v", h, got, base)
		}
	}
	// Codex scales 1ms/byte over the base, because it eats an enter that races a
	// long paste (bench-confirmed: ~600B fails at 150ms, ~900B at 700ms is fine).
	cases := []struct {
		textLen int
		want    time.Duration
	}{
		{0, base},
		{600, base + 600*time.Millisecond},
		{900, base + 900*time.Millisecond},
		{1800, base + 1800*time.Millisecond},
	}
	for _, tc := range cases {
		if got := submitDelay("codex", tc.textLen, base); got != tc.want {
			t.Errorf("submitDelay(codex, %d, base) = %v, want %v", tc.textLen, got, tc.want)
		}
	}
	// Capped so a pathologically long delivered line can't stall the drain.
	if got := submitDelay("codex", 10_000_000, base); got != maxSubmitDelay {
		t.Errorf("submitDelay(codex, huge, base) = %v, want cap %v", got, maxSubmitDelay)
	}
}

func TestSplitDirFor(t *testing.T) {
	want := []string{"right", "below", "right", "below", "right"}
	for n, w := range want {
		if got := splitDirFor(n); got != w {
			t.Errorf("splitDirFor(%d) = %q, want %q", n, got, w)
		}
	}
}

func TestSubmitConfirmable(t *testing.T) {
	for _, h := range []string{"claude", "cc", "codex", "opencode"} {
		if !submitConfirmable(h) {
			t.Errorf("submitConfirmable(%q) = false, want true", h)
		}
	}
	for _, h := range []string{"sh", "", "bash", "unknown"} {
		if submitConfirmable(h) {
			t.Errorf("submitConfirmable(%q) = true, want false", h)
		}
	}
}

func TestCaptureTail(t *testing.T) {
	// Blank lines are dropped and only the last captureTailLines survive, so the
	// transcript above the composer can't drift the comparison.
	var b strings.Builder
	for i := 0; i < captureTailLines+20; i++ {
		fmt.Fprintf(&b, "line %d\n\n", i) // interleave blanks
	}
	got := captureTail(b.String())
	lines := strings.Split(got, "\n")
	if len(lines) != captureTailLines {
		t.Fatalf("captureTail returned %d lines, want %d", len(lines), captureTailLines)
	}
	for _, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			t.Errorf("captureTail kept a blank line: %q", got)
		}
	}
	if last := lines[len(lines)-1]; last != fmt.Sprintf("line %d", captureTailLines+20-1) {
		t.Errorf("captureTail last line = %q, want the final non-blank line", last)
	}
	// Fewer lines than the window: everything non-blank is kept, in order.
	if got := captureTail("a\n\nb\n"); got != "a\nb" {
		t.Errorf("captureTail(short) = %q, want %q", got, "a\nb")
	}
}

func TestComposerBox(t *testing.T) {
	box := "╭────╮\n│ > hi │\n╰────╯"
	// A footer below the box is excluded; only the box is returned.
	if got := composerBox("transcript\n" + box + "\nfooter 7"); got != box {
		t.Errorf("composerBox dropped/kept the wrong region:\n%q", got)
	}
	// With several boxes, the bottom-most (the composer) is chosen, not a boxed
	// transcript message above it.
	two := "╭─╮\n│ old │\n╰─╯\nspacer\n" + box + "\nfooter 1"
	if got := composerBox(two); got != box {
		t.Errorf("composerBox chose the wrong box:\n%q", got)
	}
	// No border at all → "", so composerState falls back to the tail compare.
	if got := composerBox("just\nplain\nlines"); got != "" {
		t.Errorf("composerBox found a box where there is none: %q", got)
	}
}

func TestComposerState(t *testing.T) {
	const text = "[frens lead → you] run the schema check"
	withText := "transcript\n╭──────╮\n│ > " + text + " │\n╰──────╯"
	cleared := "transcript\n" + text + "\n╭──────╮\n│ >  │\n╰──────╯" // submitted copy in transcript, composer empty
	// A long paste the TUI wrapped across composer rows: `text` is no longer a
	// contiguous substring of the captured region.
	wrapped := "transcript\n╭──────╮\n│ > [frens lead → you] run\n│   the schema check │\n╰──────╯"
	// Same box and pasted text, only a status footer BELOW the box changed on
	// Enter — qa's reproduced footer-churn leak. Must NOT read as a submit.
	footer0 := "transcript\n╭──────╮\n│ > " + text + " │\n╰──────╯\nfooter 0"
	footer1 := "transcript\n╭──────╮\n│ > " + text + " │\n╰──────╯\nfooter 1"
	for _, tc := range []struct {
		name, pre, post, text string
		want                  submitState
	}{
		// Composer unchanged and still visibly holding the paste: Enter did not take.
		{"unchanged holds text", withText, withText, text, submitPending},
		// Composer changed (submitted copy scrolled into the transcript): submitted,
		// and NOT a false "pending" even though the text is still on screen — the
		// trap pre/post diffing avoids.
		{"changed is submitted", withText, cleared, text, submitObserved},
		// Long wrapped paste that never changed: can't be located, so unobservable —
		// deliver must surface this, never assume success (the no-signal gap).
		{"wrapped unchanged is unobservable", wrapped, wrapped, text, submitUnobservable},
		// Long wrapped paste that DID clear: the change alone proves it submitted.
		{"wrapped then cleared is submitted", wrapped, cleared, text, submitObserved},
		// Only the footer changed, box + paste identical: still pending, NOT a
		// submit (the box-region compare excludes the footer). qa's leak.
		{"footer churn is not a submit", footer0, footer1, text, submitPending},
		// No text to match at all, unchanged: unobservable.
		{"empty text unchanged", withText, withText, "", submitUnobservable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := composerState(tc.pre, tc.post, tc.text); got != tc.want {
				t.Errorf("composerState(%q) = %d, want %d", tc.name, got, tc.want)
			}
		})
	}
}

// TestDeliverConfirmsSubmission drives deliver() against a fake Rex whose capture
// output flips from "composer holds the paste" to "composer cleared" after a set
// number of captures, exercising fix 2: deliver presses Enter, confirms via
// capture, retries while the composer hasn't changed, and — only when it never
// clears — records a channel note so the handoff is never silently dropped. The
// split mode models a long paste the TUI wrapped across rows, where the text can't
// be located: a submit is still seen as a change, but a stuck one is reported as
// "unconfirmed" rather than silently assumed delivered.
func TestDeliverConfirmsSubmission(t *testing.T) {
	prevDeliver, prevConfirm := deliverDelayDur, confirmDelayDur
	deliverDelayDur, confirmDelayDur = 0, 0 // the fake Rex has no real TUI to wait for
	t.Cleanup(func() { deliverDelayDur, confirmDelayDur = prevDeliver, prevConfirm })

	const rex = `#!/bin/sh
case "$1" in
	send) printf '%s' "$4" > "$LAST_TEXT" ;;
	send-key) printf 'enter\n' >> "$ENTERS" ;;
	capture)
		n=$(cat "$CAPN" 2>/dev/null || echo 0); n=$((n + 1)); printf '%s' "$n" > "$CAPN"
		if [ "$n" -gt "$CLEAR_AFTER" ]; then
			printf 'transcript\n> \nbottom\n'
		elif [ "$CAP_MODE" = split ]; then
			printf 'transcript\n| [frens lead\n| handoff body wrapped |\nbottom\n'
		else
			printf 'transcript\n> %s\nbottom\n' "$(cat "$LAST_TEXT")"
		fi ;;
esac
exit 0
`
	for _, tc := range []struct {
		name       string
		mode       string // "" = composer echoes the paste; "split" = wrapped, unlocatable
		clearAfter string
		wantEnters int
		wantNote   string // substring expected on the channel; "" = no note at all
	}{
		// Clears on the 3rd capture (pre + one unchanged post), so the 2nd Enter lands.
		{"retry then submit", "", "2", 2, ""},
		// Never clears, text visible: exhausts attempts and warns it's still shown.
		{"never submits", "", "999", maxSubmitAttempts, "may not have submitted"},
		// Wrapped paste that submits on the first Enter: the change is observed, so
		// it is NOT flagged even though the text was never locatable.
		{"wrapped submit not flagged", "split", "1", 1, ""},
		// Wrapped paste that never changes: can't be observed, so surfaced as
		// unconfirmed rather than silently assumed delivered (the no-signal gap).
		{"wrapped never submits", "split", "999", maxSubmitAttempts, "no submit observed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			// Prepend dir so the fake rex wins, but keep the system PATH so the
			// script's `cat` and friends still resolve.
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("LAST_TEXT", filepath.Join(dir, "last"))
			t.Setenv("ENTERS", filepath.Join(dir, "enters"))
			t.Setenv("CAPN", filepath.Join(dir, "capn"))
			t.Setenv("CLEAR_AFTER", tc.clearAfter)
			t.Setenv("CAP_MODE", tc.mode)
			if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(rex), 0o755); err != nil {
				t.Fatal(err)
			}
			r := Run{Run: "confirm"}
			if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
				t.Fatal(err)
			}

			deliver("pane", "codex", "lead", "run the schema check", func(s string) { channelAppend(r, s) })

			enters := 0
			if b, err := os.ReadFile(filepath.Join(dir, "enters")); err == nil {
				enters = strings.Count(string(b), "enter\n")
			}
			if enters != tc.wantEnters {
				t.Errorf("deliver pressed Enter %d times, want %d", enters, tc.wantEnters)
			}
			log, _ := os.ReadFile(channelPath(r))
			if strings.Contains(string(log), "delivery to pane failed") {
				t.Errorf("unexpected hard failure logged: %s", log)
			}
			if tc.wantNote == "" {
				for _, unwanted := range []string{"may not have submitted", "no submit observed", "unconfirmed"} {
					if strings.Contains(string(log), unwanted) {
						t.Errorf("expected a clean delivery, but channel has %q: %s", unwanted, log)
					}
				}
				return
			}
			if !strings.Contains(string(log), tc.wantNote) {
				t.Errorf("channel missing note %q: %s", tc.wantNote, log)
			}
		})
	}
}

// TestDrainLoopDeliversOffThread is the fix-3 guard: a slow handoff must not stop
// the single writer from reading. It drives drainLoop with an injected delivery
// that blocks, then feeds a following `note` line and asserts the note is written
// WHILE the delivery is still in flight — proof the drain didn't serialize behind
// it. It also checks the delivery still happens and that the worker's note routes
// back to the single writer (channel.log), never written off-thread.
func TestDrainLoopDeliversOffThread(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "offthread"}
	if err := os.MkdirAll(filepath.Join(runDir(r.Run), "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	var delivered []string
	deliverFn := func(block, harness, from, msg string, note func(string)) {
		started <- struct{}{}
		<-release // hold the handoff open so the drain must proceed without it
		mu.Lock()
		delivered = append(delivered, block+"|"+msg)
		mu.Unlock()
		note("(delivered to " + block + ")")
	}

	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		drainLoop(r, pr, []Member{{Role: "bob", Harness: "codex", Block: "block-bob"}}, deliverFn)
		close(done)
	}()

	// A say to bob starts a delivery that blocks inside deliverFn.
	if _, err := pw.Write([]byte("say lead bob " + b64("handoff") + "\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("delivery never started")
	}

	// While that handoff is blocked, a following note must still be processed.
	if _, err := pw.Write([]byte("note lead k " + b64("v") + "\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for loadNotes(r)["k"].Value != "v" {
		select {
		case <-deadline:
			t.Fatal("note not processed while a delivery was in flight — the drain blocked on delivery")
		default:
			time.Sleep(2 * time.Millisecond)
		}
	}

	// Let the delivery finish, then close stdin and wait for the loop to drain.
	close(release)
	pw.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drainLoop did not return after stdin closed")
	}

	mu.Lock()
	got := append([]string(nil), delivered...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "block-bob|handoff" {
		t.Fatalf("delivery = %v, want [block-bob|handoff]", got)
	}
	// The worker's note reached channel.log through the single writer, not the
	// worker goroutine.
	log, _ := os.ReadFile(channelPath(r))
	if !strings.Contains(string(log), "(delivered to block-bob)") {
		t.Errorf("worker note did not reach channel.log via the writer: %s", log)
	}
}

func TestWaitMatch(t *testing.T) {
	cases := []struct {
		kinds []string
		line  string
		want  bool
	}{
		{[]string{"done"}, "[done:parser] shipped v3", true},
		{[]string{"done"}, "parser → all: still working", false},
		{[]string{"lead"}, "parser → lead: need a decision", true},
		{[]string{"lead"}, "parser → all: fyi", false},
		{[]string{"blocked"}, "parser is blocked: waiting on schema", true},
		{[]string{"blocked"}, "parser is working", false},
		{[]string{"done", "lead", "blocked"}, "qa → lead: ping", true},
		{[]string{"done", "lead", "blocked"}, "qa noted schema: v3", false},
		{[]string{"any"}, "literally anything", true},
		{[]string{"gated"}, "probe is gated:schema-check", true},
		{[]string{"gated"}, `probe is blocked at gate "schema-check" — awaiting PM sign-off`, true},
		{[]string{"gated"}, "probe is working", false},
		{[]string{"gated"}, "qa noted the gate design", false},
		{[]string{"blocked", "gated"}, "probe is gated:schema-check", true},
		// The roster line and ping also match behind channel.log's timestamp stamp,
		// which is what cmdWait actually feeds in.
		{[]string{"gated"}, "[12:34:56] probe is gated:schema-check", true},
		{[]string{"gated"}, `[12:34:56] probe → lead: is blocked at gate "schema-check" (schema) — awaiting PM sign-off`, true},
		// #10 regressions: loose "at gate " / "gated:" substrings must NOT false-wake
		// a gated-waiter on ordinary prose or an unrelated word.
		{[]string{"gated"}, "probe → lead: look at gate 5 before lunch", false},
		{[]string{"gated"}, "[12:34:56] qa investigated: the flaky gate", false},
		// A say whose BODY contains "is gated:x" is not the standalone roster status
		// record, so the anchored matcher leaves it alone.
		{[]string{"gated"}, "[12:34:56] probe → lead: the door is gated:locked", false},
		{[]string{"gated"}, "probe is gated:schema-check (now proceeding)", false},
		// A record carrying a SECOND "] " (a done summary ending "x is gated:y")
		// is still not a gated status: the prefix is anchored to the stamp, not any
		// "] ". It stays a `done`, not a `gated` (no early gated-wakeup).
		{[]string{"gated"}, "[12:34:56] [done:parser] flag is gated:prod", false},
		{[]string{"done"}, "[12:34:56] [done:parser] flag is gated:prod", true},
	}
	for _, tc := range cases {
		// me="" — these cases exercise the kind logic, not self-exclusion, and the
		// lines are authored by roles other than the (unresolved) caller anyway.
		if got := waitMatch(tc.kinds, tc.line, ""); got != tc.want {
			t.Errorf("waitMatch(%v, %q) = %v, want %v", tc.kinds, tc.line, got, tc.want)
		}
	}
}

// A waiter is never woken by its OWN channel echo. This is what keeps `wait
// --for lead` from returning instantly on the caller's own "me → lead:" line
// (which the hub writes a beat after the say), and it must hold for every kind
// and both with and without channel.log's stamp. me=="" (unresolved caller)
// disables the exclusion, and authorship is an exact first-field match, never a
// prefix.
func TestWaitMatchExcludesSelfAuthored(t *testing.T) {
	cases := []struct {
		name  string
		kinds []string
		line  string
		me    string
		want  bool
	}{
		{"own say to lead", []string{"lead"}, "coms → lead: PR #19 ready", "coms", false},
		{"own say to lead, stamped", []string{"lead"}, "[12:34:56] coms → lead: PR #19 ready", "coms", false},
		{"other's say to lead", []string{"lead"}, "coms → lead: PR #19 ready", "state", true},
		{"own blocked", []string{"blocked"}, "coms is blocked: stuck on rebase", "coms", false},
		{"own done", []string{"done"}, "[done:coms] shipped", "coms", false},
		{"own done, stamped", []string{"done"}, "[12:34:56] [done:coms] shipped", "coms", false},
		{"other's done", []string{"done"}, "[done:state] shipped", "coms", true},
		{"own line excluded even for any", []string{"any"}, "coms noted plan: do X", "coms", false},
		{"other's line still matches any", []string{"any"}, "state → all: fyi", "coms", true},
		{"unresolved caller disables exclusion", []string{"lead"}, "coms → lead: hi", "", true},
		{"authorship is exact, not a prefix", []string{"lead"}, "coms → lead: hi", "co", true},
	}
	for _, tc := range cases {
		if got := waitMatch(tc.kinds, tc.line, tc.me); got != tc.want {
			t.Errorf("%s: waitMatch(%v, %q, me=%q) = %v, want %v", tc.name, tc.kinds, tc.line, tc.me, got, tc.want)
		}
	}
}

// TestWaitMatchGatedPinsPingShape ties --for gated to the exact line the hub
// produces for a gate, so a reword of gatePingLine or the roster-status record
// can't silently stop `frens wait --for gated` from firing on a real gate (the
// cross-file contract, same bar as TestGatePingLineMatchesExistingWaiters).
func TestWaitMatchGatedPinsPingShape(t *testing.T) {
	for _, kind := range []string{"schema", "rebuild", "plain"} {
		g := GateRecord{Role: "gates", Name: "schema-check", Kind: kind}
		ping := "[12:34:56] gates → lead: " + gatePingLine(g) // the drain's say-to-lead record
		if !waitMatch([]string{"gated"}, ping, "lead") {
			t.Errorf("kind %q: real gate ping not caught by --for gated: %q", kind, ping)
		}
	}
	// The roster status record the drain's status case writes for "gated:<name>".
	roster := "[12:34:56] gates is gated:schema-check"
	if !waitMatch([]string{"gated"}, roster, "lead") {
		t.Errorf("real gated roster line not caught by --for gated: %q", roster)
	}
}

// A multiline body — a `say` with embedded newlines, a done summary, a note
// value — must land as ONE physical line in channel.log and the inbox. Those
// logs are strictly line-oriented (frens log / inbox / wait read one record per
// physical line), so before this a multiline body splattered across several
// lines and orphaned its continuations (no stamp, no role), one of which could
// even false-match a waiter. The body is kept intact, collapsed to a single
// " ⏎ "-joined line exactly as deliver already hands it to a pane.
func TestMultilineBodyStaysOneLinePerRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	assertOneRecordPerLine := func(path string, wantRecords int) []string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(data); n == 0 || data[n-1] != '\n' {
			t.Fatalf("%s: record not newline-terminated:\n%q", path, data)
		}
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) != wantRecords {
			t.Fatalf("%s: %d physical lines, want %d records:\n%s", path, len(lines), wantRecords, data)
		}
		for i, ln := range lines {
			if !strings.HasPrefix(ln, "[") {
				t.Errorf("%s line %d is an orphan continuation (no stamp): %q", path, i, ln)
			}
			if strings.ContainsRune(ln, '\r') {
				t.Errorf("%s line %d still carries a CR: %q", path, i, ln)
			}
		}
		return lines
	}

	// Direct boundary contract: each append is exactly one physical line, with the
	// embedded newlines/CR collapsed but nothing lost.
	r := Run{Run: "ml"}
	if err := os.MkdirAll(filepath.Join(runDir(r.Run), "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	channelAppend(r, "coms → lead: first\nsecond\nthird")
	channelAppend(r, "carriage\r\nreturn")
	inboxAppend(r, "lead", "coms", "alpha\nbeta")

	chLines := assertOneRecordPerLine(channelPath(r), 2)
	if !strings.Contains(chLines[0], "first ⏎ second ⏎ third") {
		t.Errorf("channel body not kept intact: %q", chLines[0])
	}
	ibLines := assertOneRecordPerLine(filepath.Join(runDir(r.Run), "inbox", "lead.log"), 1)
	if !strings.Contains(ibLines[0], "coms: alpha ⏎ beta") {
		t.Errorf("inbox body not kept intact: %q", ibLines[0])
	}

	// End-to-end through the hub: a multiline `say` frame (framed base64 on the
	// wire, so it arrives whole) records one channel line and one lead-inbox line,
	// both intact.
	r2 := Run{Run: "ml2"}
	if err := os.MkdirAll(filepath.Join(runDir(r2.Run), "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	drainLine(r2, nil, map[string][]pendingMsg{}, map[string]*chunkReasm{}, "say coms lead "+b64("one\ntwo\nthree"))
	sayLines := assertOneRecordPerLine(channelPath(r2), 1)
	if !strings.Contains(sayLines[0], "coms → lead: one ⏎ two ⏎ three") {
		t.Errorf("multiline say channel record = %q", sayLines[0])
	}
	leadInbox := assertOneRecordPerLine(filepath.Join(runDir(r2.Run), "inbox", "lead.log"), 1)
	if !strings.Contains(leadInbox[0], "one ⏎ two ⏎ three") {
		t.Errorf("multiline say inbox record = %q", leadInbox[0])
	}
}

func TestStampSecondsOfDay(t *testing.T) {
	cases := []struct {
		line string
		want int
	}{
		{"[12:34:56] foo → lead: hi", 12*3600 + 34*60 + 56},
		{"[00:00:00] midnight", 0},
		{"[23:59:59] eod", 23*3600 + 59*60 + 59},
		{"no stamp here", -1},
		{"[done:coms] not a time", -1}, // ':' not at the stamp positions
		{"[1a:00:00] bad digits", -1},
		{"[25:00:00] hour out of range", -1},
		{"[12:60:00] minute out of range", -1},
		{"[12:00:61] second out of range", -1},
	}
	for _, tc := range cases {
		if got := stampSecondsOfDay(tc.line); got != tc.want {
			t.Errorf("stampSecondsOfDay(%q) = %d, want %d", tc.line, got, tc.want)
		}
	}
}

func TestWithinWindow(t *testing.T) {
	const now = 12*3600 + 0*60 + 5 // 12:00:05
	cases := []struct {
		name       string
		stamp, win int
		want       bool
	}{
		{"2s ago", now - 2, 5, true},
		{"exactly at window edge", now - 5, 5, true},
		{"just past the window", now - 6, 5, false},
		{"right now", now, 5, true},
		{"future stamp (clock jitter) is not recent", now + 3, 5, false},
		{"wraps across midnight", 23*3600 + 59*60 + 59, 5, false}, // vs now=12:00:05, far away
		{"no stamp never recent", -1, 5, false},
	}
	for _, tc := range cases {
		if got := withinWindow(tc.stamp, now, tc.win); got != tc.want {
			t.Errorf("%s: withinWindow(%d, %d, %d) = %v, want %v", tc.name, tc.stamp, now, tc.win, got, tc.want)
		}
	}
	// Midnight wrap, checked at a now just after midnight.
	if !withinWindow(23*3600+59*60+59, 2, 5) { // 23:59:59 is 3s before 00:00:02
		t.Error("withinWindow failed to wrap 23:59:59 into the window at 00:00:02")
	}
	if withinWindow(23*3600+59*60+50, 2, 5) { // 23:59:50 is 12s before 00:00:02
		t.Error("withinWindow wrapped a stamp that is outside the window")
	}
}

// recentMatch is the "recent" half of recent-then-wait: it must return the first
// chronological record within the window that waitMatch accepts for the caller,
// skip stale (out-of-window) records, and skip the caller's own echo — the
// lost-wakeup fix must not reintroduce the self-match.
func TestRecentMatch(t *testing.T) {
	const now = 12*3600 + 0*60 + 5 // 12:00:05, window 5s => recent is 12:00:00..12:00:05
	data := []byte(strings.Join([]string{
		"[11:59:50] state → lead: stale, outside the window",
		"[12:00:01] [done:other] shipped early",
		"[12:00:02] state → lead: earliest recent to lead",
		"[12:00:03] coms → lead: my own echo, must be skipped",
		"[12:00:04] state → lead: a later recent to lead",
		"",
	}, "\n"))

	// Earliest recent match, with the caller's own line skipped.
	if line, ok := recentMatch(data, []string{"lead"}, "coms", now, 5); !ok || line != "[12:00:02] state → lead: earliest recent to lead" {
		t.Errorf("recentMatch(--for lead, me=coms) = (%q, %v), want the 12:00:02 line", line, ok)
	}
	// A done within the window is caught.
	if line, ok := recentMatch(data, []string{"done"}, "coms", now, 5); !ok || line != "[12:00:01] [done:other] shipped early" {
		t.Errorf("recentMatch(--for done) = (%q, %v), want the 12:00:01 done", line, ok)
	}
	// The stale 11:59:50 line is the only lead line in a 3s window => no match,
	// proving an old event can't wake --recent (the window is doing its job).
	staleOnly := []byte("[11:59:50] state → lead: stale\n[12:00:04] qa noted x: y\n")
	if line, ok := recentMatch(staleOnly, []string{"lead"}, "coms", now, 5); ok {
		t.Errorf("recentMatch returned a stale/out-of-window line: %q", line)
	}
	// When the only recent match is the caller's own, nothing matches (self-skip).
	ownOnly := []byte("[12:00:04] coms → lead: just me\n")
	if line, ok := recentMatch(ownOnly, []string{"lead"}, "coms", now, 5); ok {
		t.Errorf("recentMatch returned the caller's own recent line: %q", line)
	}
	// A different caller DOES see that same line (confirms it's self-exclusion, not
	// a matcher failure).
	if _, ok := recentMatch(ownOnly, []string{"lead"}, "state", now, 5); !ok {
		t.Error("recentMatch excluded a line not authored by the caller")
	}
}

// End-to-end of --recent's hit path: an event already in channel.log when wait
// starts (plain wait would set its offset past it and block to timeout) is caught
// by the recent-tail scan and printed at once — the recent scan returns before
// the block loop, so --timeout never fires. Also confirms the caller resolves
// from FRENS_ME and its own echo would be skipped (the event is another role's).
func TestCmdWaitRecentCatchesAlreadyLandedEvent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("FRENS_ME", "coms") // caller is coms; the event below is state's
	t.Setenv("REX_BLOCK", "")
	r := Run{Run: "recent"}
	if err := os.MkdirAll(runDir(r.Run), 0o755); err != nil {
		t.Fatal(err)
	}
	saveRun(r)
	channelAppend(r, "state → lead: landed just before wait") // stamped "now"

	output, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = output
	cmdWait([]string{"--run", r.Run, "--for", "lead", "--recent", "--timeout", "10"})
	os.Stdout = oldStdout
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); !strings.Contains(got, "state → lead: landed just before wait") {
		t.Errorf("wait --recent did not print the already-landed event; got %q", got)
	}
}
