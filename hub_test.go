package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withHubCapture installs a hubDisplay sink that records what the hub pane would
// render (through formatChannelLine, the same formatter frens channel uses) and
// returns the slice of rendered lines plus a restore func. It mirrors exactly
// what cmdHubDrain wires up, minus the tty, so a test can assert on the hub's
// human-facing output.
func withHubCapture(t *testing.T) (*[]string, func()) {
	t.Helper()
	var shown []string
	prev := hubDisplay
	hubDisplay = func(stamped string) {
		shown = append(shown, formatChannelLine(stamped, 6, false))
	}
	return &shown, func() { hubDisplay = prev }
}

// TestHubDisplayRendersDecodedNoBase64 drives the real path a say frame takes
// through the hub — drainLine -> channelAppend -> the hubDisplay sink — and pins
// that the hub pane shows the decoded message, channel-style, and never the
// base64 wire payload. Targeting the lead keeps delivery to zero panes, so the
// test drives no rex.
func TestHubDisplayRendersDecodedNoBase64(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "hubdisp"}
	if err := os.MkdirAll(filepath.Join(runDir(r.Run), "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}

	shown, restore := withHubCapture(t)
	defer restore()

	secret := "ship it — and no base64 in the hub, please"
	payload := b64(secret)
	drainLine(r, nil, map[string][]pendingMsg{}, map[string]*chunkReasm{}, "say coms lead "+payload)

	joined := strings.Join(*shown, "\n")
	if !strings.Contains(joined, secret) {
		t.Errorf("hub did not render the decoded message; got %q", joined)
	}
	if strings.Contains(joined, payload) {
		t.Errorf("hub leaked the base64 wire payload %q in %q", payload, joined)
	}
	if !strings.Contains(joined, "coms") || !strings.Contains(joined, "lead") {
		t.Errorf("hub line is not channel-shaped (from -> to); got %q", joined)
	}
}

// TestHubDisplayChunkedMessageDecodes proves the multi-line-safety path stays
// clean too: a message split into chunk frames (each a base64 body) reassembles
// and surfaces in the hub decoded, with none of the chunk payloads leaking. This
// is the case the base64 wire encoding exists for, so it is the one most worth
// pinning.
func TestHubDisplayChunkedMessageDecodes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := Run{Run: "hubchunk"}
	if err := os.MkdirAll(filepath.Join(runDir(r.Run), "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}

	shown, restore := withHubCapture(t)
	defer restore()

	// A payload big enough that the framed say line exceeds maxFrameBytes and so
	// chunkFrames splits it into more than one frame.
	secret := strings.Repeat("multiline-safe-", 60) // ~900 raw bytes
	whole := "say coms lead " + b64(secret)
	frames := chunkFrames(whole)
	if len(frames) < 2 {
		t.Fatalf("expected the payload to split into >1 chunk frame; got %d", len(frames))
	}

	members := []Member(nil)
	pending := map[string][]pendingMsg{}
	chunks := map[string]*chunkReasm{}
	for _, fr := range frames {
		members = drainLine(r, members, pending, chunks, fr)
	}

	joined := strings.Join(*shown, "\n")
	if !strings.Contains(joined, secret) {
		t.Errorf("hub did not render the reassembled decoded message; got %q", joined)
	}
	for _, fr := range frames {
		// Each chunk frame's trailing field is a base64 body; none may appear.
		if b := strings.Fields(fr); len(b) == 5 && strings.Contains(joined, b[4]) {
			t.Errorf("hub leaked a chunk frame's base64 body %q", b[4])
		}
	}
}

// TestSilenceInputEchoNoopOffTTY confirms the echo-silencer degrades safely when
// stdin is not a terminal (tests, a pipe): it must no-op and hand back a restore
// func that is safe to call, never shelling out to stty against a non-tty.
func TestSilenceInputEchoNoopOffTTY(t *testing.T) {
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	defer wr.Close()
	if isCharDevice(rd) {
		t.Skip("pipe reported as a char device; cannot exercise the no-tty path here")
	}
	restore := silenceInputEcho(rd)
	if restore == nil {
		t.Fatal("silenceInputEcho returned a nil restore func")
	}
	restore() // must not panic
}
