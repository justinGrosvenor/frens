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
		to   string
		want [][2]string
	}{
		{"all", [][2]string{{"docs", "block-docs"}, {"review", "block-review"}}},
		{"lead", [][2]string{{"lead", "block-lead"}}},
		{"review", [][2]string{{"review", "block-review"}}},
	} {
		t.Run(tc.to, func(t *testing.T) {
			got := resolveTargets(run, members, tc.to, "tests")
			if !slices.Equal(got, tc.want) {
				t.Errorf("targets = %v, want %v", got, tc.want)
			}
		})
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
