package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---- transport: push a framed line into the hub intake pane ----------------

// maxFrameBytes keeps one pushed line under the PTY canonical-mode line limit
// (~1024 bytes on macOS, 4096 on Linux). A longer line is truncated by the tty
// before the drain ever reads it, silently corrupting the base64 — so we refuse
// it loudly until chunking lands (see Status in the README).
const maxFrameBytes = 900

// withPushLock serializes every pusher on this host into the run's hub pane, so
// two frens posting at the same moment can't interleave `send`/`send-key` on the
// single-writer stream (which would merge two frames into one unparseable line).
// Host-local by design; cross-host pushers are a concern for remote placement,
// still planned. Best-effort: a lock we can't take never blocks coms.
func withPushLock(r Run, fn func()) {
	f, err := os.OpenFile(filepath.Join(runDir(r.Run), "push.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		fn()
		return
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX) != nil {
		fn()
		return
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	fn()
}

func push(r Run, line string) {
	if r.HubBlock == "" {
		die("no hub block for run %s (corrupt run.json?)", r.Run)
	}
	if len(line) > maxFrameBytes {
		die("message too long (%d bytes framed, max %d until chunking lands); shorten it", len(line), maxFrameBytes)
	}
	withPushLock(r, func() {
		// No ingest delay here (unlike deliver): the hub pane runs `frens
		// hub-drain`, a line reader over stdin, not a TUI — it has no paste/enter
		// race and must stay fast, since every frame funnels through it.
		rexOut("send", "-b", r.HubBlock, line)
		rexOut("send-key", "-b", r.HubBlock, "enter")
	})
}

// deliverDelayDur is the pause between sending a message's text to a fren's pane
// and the enter keystroke that submits it. A TUI harness (claude/codex) ingests a
// pasted line asynchronously; firing enter too soon can leave the text sitting
// unsubmitted in the input until a human hits enter. Tunable via
// FRENS_DELIVER_DELAY_MS (milliseconds, default 150); a non-numeric or negative
// value falls back to the default. Read once at startup — the hub-drain delivers
// in a loop and its env is fixed for the life of the process.
var deliverDelayDur = loadDeliverDelay()

func loadDeliverDelay() time.Duration {
	d := 150 * time.Millisecond
	if v := env("FRENS_DELIVER_DELAY_MS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			d = time.Duration(n) * time.Millisecond
		}
	}
	return d
}

// deliver types a message into a fren's own pane (its next turn). The delay
// between the text send and the enter lets the TUI ingest the paste first; see
// deliverDelayDur. (push() deliberately has no such delay — its target is a line
// reader, not a TUI.)
func deliver(block, from, msg string) {
	rexOut("send", "-b", block, fmt.Sprintf("[frens %s → you] %s", from, oneline(msg)))
	time.Sleep(deliverDelayDur)
	rexOut("send-key", "-b", block, "enter")
}

func oneline(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ⏎ "))
}

// validToken reports whether v is a safe single token: non-empty and only
// [A-Za-z0-9_-]. This keeps roles out of filesystem paths (no `/` or `..`) and
// off the wire protocol (no spaces).
func validToken(v string) bool {
	if v == "" {
		return false
	}
	for _, c := range v {
		if c == '-' || c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			continue
		}
		return false
	}
	return true
}

func mustToken(name, v string) {
	if !validToken(v) {
		die("%s must match [A-Za-z0-9_-] (got %q)", name, v)
	}
}
