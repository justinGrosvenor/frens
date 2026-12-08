package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ---- hub-drain: the single-writer coordinator ------------------------------

// resolveTargets returns the {role, block} pairs a message addressed to `to`
// (from `from`) should be delivered to. The lead is NEVER a typed target: it
// reads the channel log (channelAppend runs before any delivery), so typing a
// delivery into the PM's own interactive pane would clobber its input. "all"
// reaches every other member; "lead" yields no targets; anything else is a
// single named role (empty if unknown).
func resolveTargets(r Run, members []Member, to, from string) [][2]string {
	var out [][2]string // {role, block}
	switch to {
	case "all":
		for _, m := range members {
			if m.Role != from {
				out = append(out, [2]string{m.Role, m.Block})
			}
		}
	case "lead":
		// No targets: the lead reads the channel log; it is not typed into.
	default:
		for _, m := range members {
			if m.Role == to {
				out = append(out, [2]string{m.Role, m.Block})
			}
		}
	}
	return out
}

// harnessFor returns the harness of the member with this role, or "" if the role
// is unknown. deliver uses it to size the submit delay for the target's TUI (see
// submitDelay); an unknown role falls back to the non-codex base delay.
func harnessFor(members []Member, role string) string {
	for _, m := range members {
		if m.Role == role {
			return m.Harness
		}
	}
	return ""
}

// dispatcher hands a ready delivery off to whatever will actually type it into
// the target pane. In the live hub it enqueues onto the off-thread delivery
// worker (so the single writer never blocks on a slow TUI handoff); tests pass a
// synchronous one. block/harness/from/msg are the same args deliver takes.
type dispatcher func(block, harness, from, msg string)

// deliveryQueueDepth bounds the off-thread delivery backlog. A single broadcast
// fans out to at most the team size (far under this), so dispatch never blocks
// mid-fan-out and the loop keeps reading; the depth only backstops a sustained
// cross-message burst, where it applies bounded backpressure rather than growing
// without limit. notes is sized one larger (deliver emits ≤1 note per handoff),
// so the worker can always deposit its note without blocking — no deadlock.
const deliveryQueueDepth = 256

// hubDisplay, when non-nil, renders one channel.log line (exactly as
// channelAppend just wrote it) to the hub pane. cmdHubDrain installs it so that
// pane reads like `frens channel` — decoded, aligned, coloured — instead of the
// raw base64 wire frames rex echoes into its stdin. It stays nil for `frens init`
// and tests, where channelAppend must not touch stdout. It is only ever called on
// the drain's single writer goroutine, so it needs no synchronisation.
var hubDisplay func(stampedLine string)

func cmdHubDrain(args []string) {
	_, fl := parse(args)
	r := loadRun(fl["run"])
	members := loadRoster(r)
	color := colorEnabled()

	// rex relays each wire frame by typing it into this process's stdin; a
	// terminal echoes that input, and that echo is the raw base64 a human was
	// seeing in the hub pane. Silence the echo (best-effort; a no-op when stdin is
	// not a tty) and render a decoded, channel-style line per frame via hubDisplay
	// below instead. The base64 WIRE encoding itself is unchanged — only the
	// human-facing display decodes.
	restoreEcho := silenceInputEcho(os.Stdin)
	defer restoreEcho()

	fmt.Println(paint(fmt.Sprintf("frens hub — %s", r.Run), color, 1))
	if r.Goal != "" {
		fmt.Println(dim("goal: "+clipSummary(r.Goal), color))
	}
	hubDisplay = func(stamped string) {
		// Width tracks the live roster so columns align as roles join, exactly like
		// cmdChannel. loadRoster is cheap next to coms volume and always current:
		// join/status/done save the roster before the channelAppend that displays here.
		fmt.Println(formatChannelLine(stamped, roleColWidth(loadRoster(r)), color))
	}
	defer func() { hubDisplay = nil }()

	drainLoop(r, os.Stdin, members, deliver)
}

// silenceInputEcho turns off terminal echo on the hub pane's stdin so the raw
// wire frames rex types into it are not shown; the hub renders a decoded line per
// frame instead (see cmdHubDrain). It shells out to stty — stdlib-only, portable
// across macOS and Linux, and consistent with how the rest of frens drives rex and
// git. Best-effort: when stdin is not a character device (tests, a pipe) it is a
// no-op. Returns a restore func that turns echo back on.
func silenceInputEcho(f *os.File) func() {
	if !isCharDevice(f) {
		return func() {}
	}
	stty := func(arg string) {
		cmd := exec.Command("stty", arg)
		cmd.Stdin = f
		_ = cmd.Run()
	}
	stty("-echo")
	return func() { stty("echo") }
}

// isCharDevice reports whether f is a character device (a terminal), as opposed
// to a pipe or regular file. Used to keep silenceInputEcho a no-op off a tty.
func isCharDevice(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// drainLoop is the single-writer coordinator. It is the ONLY goroutine that
// writes channel.log / roster.json / notes.json / inbox. The slow part of a
// handoff — typing into a TUI pane and waiting out its submit+confirm (deliver) —
// runs on a separate worker goroutine, so a long broadcast (say-all, or a done
// fan-out) never stops the loop from reading its input: before this split the
// drain blocked for the SUM of every target's submit delay while not reading
// stdin. The worker reports delivery notes back over a channel, and the loop
// writes them, so channel.log stays single-writer too. Per-target order is
// preserved because a single worker drains the queue in FIFO order.
//
// deliverFn is injected so a test can drive the loop without a live pane.
func drainLoop(r Run, in io.Reader, members []Member, deliverFn func(block, harness, from, msg string, note func(string))) {
	pending := map[string][]pendingMsg{} // messages for roles that have not joined yet
	chunks := map[string]*chunkReasm{}   // in-flight chunked messages, keyed by msgid

	jobs := make(chan deliveryJob, deliveryQueueDepth)
	notes := make(chan string, deliveryQueueDepth+1)
	go func() {
		for j := range jobs {
			deliverFn(j.block, j.harness, j.from, j.msg, func(s string) { notes <- s })
		}
		close(notes)
	}()
	dispatch := func(block, harness, from, msg string) {
		jobs <- deliveryJob{block: block, harness: harness, from: from, msg: msg}
	}

	// A reader goroutine turns the blocking stdin read into a channel the loop can
	// select on alongside delivery notes. bufio.Reader (not Scanner): no per-line
	// length cap, and a read error on one line does not kill the writer.
	lines := make(chan string)
	go func() {
		rd := bufio.NewReader(in)
		for {
			raw, err := rd.ReadString('\n')
			if line := strings.TrimSpace(raw); line != "" {
				lines <- line
			}
			if err != nil {
				if err != io.EOF {
					fmt.Fprintf(os.Stderr, "frens hub-drain: stdin read error: %v\n", err)
				}
				close(lines)
				return
			}
		}
	}()

	for lines != nil {
		select {
		case line, ok := <-lines:
			if !ok {
				lines = nil // stdin closed; stop selecting it and shut down below
				continue
			}
			members = drainLineDispatched(r, members, pending, chunks, dispatch, line)
		case note := <-notes:
			channelAppend(r, note)
		}
	}
	// stdin is closed: let the worker finish the queued deliveries, writing their
	// notes here (still the single writer), then stop. Closing jobs ends the
	// worker, which closes notes when the backlog is drained.
	close(jobs)
	for note := range notes {
		channelAppend(r, note)
	}
}

// deliveryJob is one handoff queued for the off-thread delivery worker.
type deliveryJob struct{ block, harness, from, msg string }

// drainLine applies one framed line to the hub state and returns the (possibly
// updated) member list. It is the only writer of channel/roster/inbox.
// pendingMsg is a message addressed to a role that has not joined yet; the drain
// holds it and flushes it when that role's join frame lands (see drainLine).
type pendingMsg struct{ from, msg string }

// chunkReasm holds the partial payload of one chunked message as its frames
// arrive. parts is keyed by seq so an out-of-order or duplicate seq is
// idempotent — a repeat overwrites the same slot and never double-counts toward
// completion. stamp (arrival of the first frame) orders eviction when the
// reassembly buffer is over its bounds; bytes is this message's buffered size,
// summed for the global byte cap.
type chunkReasm struct {
	total int
	parts map[int]string
	bytes int
	stamp int64
}

// Bounds on the reassembly buffer, so a flood of chunk frames or a message whose
// frames never all arrive cannot grow the drain's memory without limit. On
// overflow the oldest in-flight message is dropped with a channel note.
const (
	maxReasmMsgs  = 64
	maxReasmBytes = 1 << 20 // 1 MiB across all in-flight chunked messages
)

// drainLine applies one framed line with synchronous, in-line delivery on the
// calling goroutine. It is retained for callers and tests that drive the drain
// directly; the live hub uses drainLineDispatched via drainLoop so delivery runs
// off the single-writer thread. Delivery notes route straight to channelAppend
// here, which is correct because the caller IS the writer.
func drainLine(r Run, members []Member, pending map[string][]pendingMsg, chunks map[string]*chunkReasm, line string) []Member {
	return drainLineDispatched(r, members, pending, chunks, syncDispatch(r), line)
}

// syncDispatch delivers in-line on the calling goroutine (the pre-fix behavior),
// routing each delivery note straight to channelAppend.
func syncDispatch(r Run) dispatcher {
	return func(block, harness, from, msg string) {
		deliver(block, harness, from, msg, func(s string) { channelAppend(r, s) })
	}
}

// drainLineDispatched is drainLine with delivery decoupled: instead of typing
// into panes itself, it hands each delivery to dispatch, which the live hub
// routes to the off-thread worker. Everything it writes directly
// (channel/roster/notes/inbox) stays on the caller's goroutine, so when the
// caller is drainLoop's single writer those files keep their single writer.
func drainLineDispatched(r Run, members []Member, pending map[string][]pendingMsg, chunks map[string]*chunkReasm, dispatch dispatcher, line string) []Member {
	f := strings.Fields(line)
	if len(f) == 0 {
		// Blank or whitespace-only line. cmdHubDrain already skips these, but
		// drainLine is also re-entered on a reassembled line (see drainChunk), so
		// guard here too rather than index f[0] on an empty slice.
		return members
	}
	switch f[0] {
	case "chunk":
		return drainChunk(r, members, pending, chunks, dispatch, f)
	case "say":
		if len(f) < 4 {
			return members
		}
		from, to, msg := f[1], f[2], unb64(f[3])
		channelAppend(r, fmt.Sprintf("%s → %s: %s", from, to, msg))
		if to == "lead" {
			// The lead is never a typed target, so a message to the PM would
			// otherwise only scroll past in the channel. Record it in the lead's
			// inbox so `frens inbox` can surface it as something needing attention.
			inboxAppend(r, "lead", from, msg)
		}
		targets := resolveTargets(r, members, to, from)
		if len(targets) == 0 && to != "all" && to != "lead" {
			// The named role is not on the team yet — hold the message and flush
			// it when that role joins, instead of dropping it. A fast fren can
			// address a teammate before the teammate's join frame lands.
			pending[to] = append(pending[to], pendingMsg{from: from, msg: msg})
			channelAppend(r, fmt.Sprintf("(held for %q until it joins)", to))
		}
		for _, t := range targets {
			dispatch(t[1], harnessFor(members, t[0]), from, msg)
			inboxAppend(r, t[0], from, msg)
		}
	case "note":
		if len(f) < 4 {
			return members
		}
		from, key, value := f[1], f[2], unb64(f[3])
		notes := loadNotes(r)
		// Note.At is a note's OWN display timestamp in notes.json; no reader parses
		// it, so it intentionally stays time-of-day here even though the channel.log
		// record stamp is now dated (stampLayout). Dating it for one consistent
		// timestamp story is a deliberate, tracked follow-up, not an oversight.
		notes[key] = Note{Key: key, Value: value, From: from, At: time.Now().Format("15:04:05")}
		saveNotes(r, notes)
		// A note is recorded context, not a broadcast turn: record it on the
		// channel but do NOT deliver into any pane.
		channelAppend(r, fmt.Sprintf("%s noted %s: %s", from, key, value))
	case "join":
		if len(f) < 4 {
			return members
		}
		role, harness, block := f[1], f[2], f[3]
		slice := readBrief(r, role)
		members = append(members, Member{Role: role, Harness: harness, Block: block, Status: "working", Slice: slice})
		saveRoster(r, members)
		channelAppend(r, fmt.Sprintf("%s joined (%s) — %s", role, harness, oneline(slice)))
		// Flush any messages that arrived for this role before it joined.
		if queued := pending[role]; len(queued) > 0 {
			for _, pm := range queued {
				dispatch(block, harness, pm.from, pm.msg)
				inboxAppend(r, role, pm.from, pm.msg)
			}
			delete(pending, role)
			channelAppend(r, fmt.Sprintf("(delivered %d held message(s) to %s)", len(queued), role))
		}
	case "done":
		if len(f) < 3 {
			return members
		}
		role, summary := f[1], unb64(f[2])
		for i := range members {
			if members[i].Role == role {
				members[i].Status = "done"
			}
		}
		saveRoster(r, members)
		channelAppend(r, fmt.Sprintf("[done:%s] %s", role, summary))
		inboxAppend(r, "lead", role, "done: "+summary)
		for _, t := range resolveTargets(r, members, "all", role) {
			dispatch(t[1], harnessFor(members, t[0]), role, "[done] "+summary)
		}
	case "status":
		// A fren raising or clearing its hand (frens blocked / frens working).
		// The hub is the single writer of roster status; a blocked status is also
		// surfaced to the lead's inbox so the PM sees the raise-hand, not just the
		// roster colour.
		if len(f) < 3 {
			return members
		}
		role, state := f[1], f[2]
		reason := ""
		if len(f) >= 4 {
			reason = unb64(f[3])
		}
		for i := range members {
			if members[i].Role == role {
				members[i].Status = state
			}
		}
		saveRoster(r, members)
		if state == "blocked" {
			note := "blocked"
			if reason != "" {
				note += ": " + reason
			}
			channelAppend(r, role+" is "+note)
			inboxAppend(r, "lead", role, note)
		} else {
			channelAppend(r, fmt.Sprintf("%s is %s", role, state))
		}
	default:
		// An unrecognised verb. Record it on the channel (so the hub shows it
		// decoded, like everything else) rather than printing the raw frame, which
		// could carry a base64 payload into the human-read pane.
		channelAppend(r, fmt.Sprintf("(ignored unknown frame: verb %q, %d fields)", f[0], len(f)))
	}
	return members
}

// drainChunk accumulates one `chunk <msgid> <seq> <total> <b64>` frame. When all
// `total` parts of a msgid have arrived it reconstructs the original framed line
// and feeds it back through drainLine, so a chunked message is processed exactly
// as if it had arrived whole. Out-of-order and duplicate seqs are safe (parts is
// keyed by seq); a bad or inconsistent frame is dropped without corrupting the
// buffer, which is also bounded (see boundChunks).
func drainChunk(r Run, members []Member, pending map[string][]pendingMsg, chunks map[string]*chunkReasm, dispatch dispatcher, f []string) []Member {
	if len(f) < 5 {
		return members
	}
	id, part := f[1], unb64(f[4])
	seq, err1 := strconv.Atoi(f[2])
	total, err2 := strconv.Atoi(f[3])
	// Reject a malformed frame. part == "" means unb64 failed (it swallows the
	// decode error) or the piece is empty; chunkFrames never emits an empty chunk,
	// so either way accepting it would count a bad frame toward completion —
	// silently truncating the reassembled line and evading the byte accounting.
	if err1 != nil || err2 != nil || total <= 0 || seq < 0 || seq >= total || part == "" {
		// Record the drop on the channel rather than printing the raw frame, whose
		// payload is base64 and must not reach the human-read hub pane.
		channelAppend(r, fmt.Sprintf("(dropped malformed chunk frame for %q)", f[1]))
		return members
	}
	st := chunks[id]
	switch {
	case st == nil:
		st = &chunkReasm{total: total, parts: map[int]string{}, stamp: time.Now().UnixNano()}
		chunks[id] = st
	case total != st.total:
		// Same id, disagreeing total: a corrupt or colliding stream. Drop the
		// partial rather than reassemble a mangled line.
		delete(chunks, id)
		channelAppend(r, fmt.Sprintf("(dropped chunked message %s: inconsistent total)", id))
		return members
	}
	if _, dup := st.parts[seq]; !dup {
		st.parts[seq] = part
		st.bytes += len(part)
	}
	// Completeness is checked BEFORE eviction. A message whose final frame has
	// just arrived is reassembled, removed from the buffer, and delivered
	// immediately, so boundChunks can never drop it — not even when it is the
	// oldest in-flight entry and this very frame (a 65th stream, say) pushes the
	// buffer past maxReasmMsgs. Running eviction first, as the code used to, could
	// silently evict a fully received message. Removing the completed entry also
	// returns the buffer to within its bounds — it only ever grew by this one
	// frame — so no eviction is needed on this path.
	if len(st.parts) >= st.total {
		var sb strings.Builder
		for i := 0; i < st.total; i++ {
			sb.WriteString(st.parts[i])
		}
		delete(chunks, id)
		// No diagnostic print here: the reassembled line is fed straight back
		// through the dispatcher below, so it surfaces decoded on the channel (and
		// in the hub) exactly as if it had arrived whole — no base64, no `·` noise.
		return drainLineDispatched(r, members, pending, chunks, dispatch, sb.String())
	}
	// Still incomplete: enforce the reassembly-buffer bounds, which may evict the
	// oldest in-flight message (possibly this one, if its frames alone exceed the
	// byte cap). Then wait for the remaining frames.
	boundChunks(r, chunks)
	return members
}

// boundChunks drops the oldest in-flight chunked message (noting it on the
// channel) until both the message-count and total-byte caps hold. Called after
// each frame is buffered.
func boundChunks(r Run, chunks map[string]*chunkReasm) {
	for len(chunks) > maxReasmMsgs || totalChunkBytes(chunks) > maxReasmBytes {
		oldest, oldestStamp := "", int64(0)
		for id, st := range chunks {
			if oldest == "" || st.stamp < oldestStamp {
				oldest, oldestStamp = id, st.stamp
			}
		}
		if oldest == "" {
			return
		}
		st := chunks[oldest]
		delete(chunks, oldest)
		channelAppend(r, fmt.Sprintf("(dropped incomplete chunked message %s: %d/%d parts, reassembly buffer full)", oldest, len(st.parts), st.total))
	}
}

func totalChunkBytes(chunks map[string]*chunkReasm) int {
	n := 0
	for _, st := range chunks {
		n += st.bytes
	}
	return n
}
