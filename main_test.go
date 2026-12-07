package main

import (
	"maps"
	"slices"
	"testing"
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
	for _, v := range []string{"docs", "tests_v2", "a-b-c", "Role1"} {
		if !validToken(v) {
			t.Errorf("validToken(%q) = false, want true", v)
		}
	}
	// empties, whitespace, and anything that could escape the inbox path.
	for _, v := range []string{"", "has space", "../etc", "a/b", "a.b", "a\tb"} {
		if validToken(v) {
			t.Errorf("validToken(%q) = true, want false", v)
		}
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
		{"codex", "auto", []string{"codex", "--ask-for-approval", "never", "--sandbox", "workspace-write", "BRIEF"}, false},
		{"codex", "manual", []string{"codex", "BRIEF"}, false},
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
