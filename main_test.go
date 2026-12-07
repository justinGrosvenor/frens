package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
		harness, approvals string
		want               []string
		wantErr            bool
	}{
		{"claude", "auto", []string{"claude", "--dangerously-skip-permissions", "BRIEF"}, false},
		{"cc", "manual", []string{"claude", "BRIEF"}, false},
		{"codex", "auto", []string{"codex", "-c", "shell_environment_policy.inherit=all", "--ask-for-approval", "never", "--sandbox", "danger-full-access", "BRIEF"}, false},
		{"codex", "manual", []string{"codex", "-c", "shell_environment_policy.inherit=all", "BRIEF"}, false},
		{"opencode", "auto", []string{"opencode", "run", "--auto", "BRIEF"}, false},
		{"opencode", "manual", []string{"opencode", "--prompt", "BRIEF"}, false},
		{"sh", "auto", []string{"bash"}, false},
		{"nope", "auto", nil, true},
	} {
		got, err := launchArgv(tc.harness, tc.approvals, "BRIEF")
		if tc.wantErr {
			if err == nil {
				t.Errorf("launchArgv(%q): expected error", tc.harness)
			}
			continue
		}
		if err != nil {
			t.Errorf("launchArgv(%q): unexpected error %v", tc.harness, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("launchArgv(%q,%q) = %v, want %v", tc.harness, tc.approvals, got, tc.want)
		}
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
	drainLine(r, nil, pending, "say alice bob "+b64("ping"))
	if len(pending["bob"]) != 1 || pending["bob"][0].from != "alice" || pending["bob"][0].msg != "ping" {
		t.Fatalf("message to an unjoined role was not held: %+v", pending)
	}
}
