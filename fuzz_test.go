package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Fuzz targets for the untrusted byte paths: anything a fren pushes arrives as a
// framed line on the hub's stdin, is base64-decoded, and (when long) split into
// chunk frames the hub reassembles. These are the places a crash or a silent
// corruption would hide. The seed corpus runs under plain `go test`; explore with
// `go test -run=^$ -fuzz=FuzzName -fuzztime=20s .`.

// FuzzB64RoundTrip: unb64(b64(s)) must reproduce s exactly for ANY input —
// newlines, spaces, invalid UTF-8, the lot — since the whole framing depends on
// a payload surviving the base64 round-trip intact.
func FuzzB64RoundTrip(f *testing.F) {
	f.Add("")
	f.Add("the schema moved to v3")
	f.Add("line1\nline2\ttab ⏎ unicode ✓")
	f.Add(string([]byte{0x00, 0xff, 0xfe, 0x80}))
	f.Fuzz(func(t *testing.T, s string) {
		if got := unb64(b64(s)); got != s {
			t.Fatalf("b64 round-trip lost data: got %q want %q", got, s)
		}
	})
}

// FuzzChunkRoundTrip: chunkFrames must be lossless and frame-bounded. Every frame
// stays under the PTY line cap, the seqs are 0..total-1 with no gaps or dupes,
// and concatenating the decoded payloads in seq order reproduces the line — the
// exact guarantee drainChunk relies on to rebuild a split message.
func FuzzChunkRoundTrip(f *testing.F) {
	f.Add("short")
	f.Add(strings.Repeat("x", 1000))
	f.Add(strings.Repeat("say parser the schema moved ", 100))
	f.Fuzz(func(t *testing.T, line string) {
		if line == "" {
			return // push never chunks an empty line
		}
		frames := chunkFrames(line)
		if len(frames) == 0 {
			t.Fatalf("no frames for %d-byte line", len(line))
		}
		seen := make([]bool, len(frames))
		parts := make([]string, len(frames))
		for _, fr := range frames {
			if len(fr) > maxFrameBytes {
				t.Fatalf("frame over PTY cap: %d > %d", len(fr), maxFrameBytes)
			}
			ff := strings.Fields(fr)
			if len(ff) != 5 || ff[0] != "chunk" {
				t.Fatalf("bad frame shape: %q", fr)
			}
			seq, err := strconv.Atoi(ff[2])
			if err != nil || seq < 0 || seq >= len(frames) {
				t.Fatalf("bad seq %q (of %d frames)", ff[2], len(frames))
			}
			total, err := strconv.Atoi(ff[3])
			if err != nil || total != len(frames) {
				t.Fatalf("bad total %q (want %d)", ff[3], len(frames))
			}
			if seen[seq] {
				t.Fatalf("duplicate seq %d", seq)
			}
			seen[seq] = true
			parts[seq] = unb64(ff[4])
		}
		if got := strings.Join(parts, ""); got != line {
			t.Fatalf("chunk round-trip mismatch: got %d bytes, want %d", len(got), len(line))
		}
	})
}

// FuzzParse: the flag parser must never panic on arbitrary argv — a fren's args
// reach it directly.
func FuzzParse(f *testing.F) {
	f.Add("--run abc say all hello")
	f.Add("--key=value -- --not-a-flag")
	f.Add("----")
	f.Add("--")
	f.Fuzz(func(t *testing.T, raw string) {
		_, _ = parse(strings.Split(raw, " "))
	})
}

// FuzzDrainLine: the hub's single writer must survive ANY line a fren can push
// without panicking (it may ignore or hold garbage, but never crash — a crash
// here takes down coordination for the whole team). Fresh empty state per input,
// so no delivery ever execs a real rex; the goal is pure panic-proofing.
func FuzzDrainLine(f *testing.F) {
	f.Setenv("HOME", f.TempDir())
	r := Run{Run: "fuzz"}
	if err := os.MkdirAll(filepath.Join(runDir(r.Run), "inbox"), 0o755); err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{
		"say parser all " + b64("hi"),
		"done parser " + b64("done"),
		"note k value " + b64("v3"),
		"join parser codex block:1",
		"status parser blocked " + b64("stuck on schema"),
		"chunk id 0 2 " + b64("part"),
		"", "garbage", "say", "chunk x y z w", "status",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		_ = drainLine(
			r,
			[]Member{},
			map[string][]pendingMsg{},
			map[string]*chunkReasm{},
			line,
		)
	})
}
