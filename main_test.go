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
		{Role: "docs", Block: "block-docs"},
		{Role: "tests", Block: "block-tests"},
		{Role: "review", Block: "block-review"},
	}
	for _, tc := range []struct {
		name, to, from string
		want           [][2]string
	}{
		// "all" from a member reaches every OTHER member AND the lead.
		{"all-from-member", "all", "tests",
			[][2]string{{"docs", "block-docs"}, {"review", "block-review"}, {"lead", "block-lead"}}},
		// "all" from the lead reaches every member and not the lead itself.
		{"all-from-lead", "all", "lead",
			[][2]string{{"docs", "block-docs"}, {"tests", "block-tests"}, {"review", "block-review"}}},
		{"lead", "lead", "tests", [][2]string{{"lead", "block-lead"}}},
		{"named", "review", "tests", [][2]string{{"review", "block-review"}}},
		// an unknown target resolves to nobody (the drain warns on the channel).
		{"unknown", "nobody", "tests", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveTargets(run, members, tc.to, tc.from)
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
