package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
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

func cmdHubDrain(args []string) {
	_, fl := parse(args)
	r := loadRun(fl["run"])
	members := loadRoster(r)
	pending := map[string][]pendingMsg{} // messages for roles that have not joined yet
	chunks := map[string]*chunkReasm{}   // in-flight chunked messages, keyed by msgid
	fmt.Printf("frens hub draining run %s — goal: %s\n", r.Run, r.Goal)

	// bufio.Reader (not Scanner): no per-line length cap, and a read error on
	// one line does not have to kill the single writer for the whole team.
	rd := bufio.NewReader(os.Stdin)
	for {
		raw, err := rd.ReadString('\n')
		if line := strings.TrimSpace(raw); line != "" {
			members = drainLine(r, members, pending, chunks, line)
		}
		if err != nil {
			if err != io.EOF {
				fmt.Fprintf(os.Stderr, "frens hub-drain: stdin read error: %v\n", err)
			}
			return
		}
	}
}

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

func drainLine(r Run, members []Member, pending map[string][]pendingMsg, chunks map[string]*chunkReasm, line string) []Member {
	f := strings.Fields(line)
	if len(f) == 0 {
		// Blank or whitespace-only line. cmdHubDrain already skips these, but
		// drainLine is also re-entered on a reassembled line (see drainChunk), so
		// guard here too rather than index f[0] on an empty slice.
		return members
	}
	switch f[0] {
	case "chunk":
		return drainChunk(r, members, pending, chunks, f, line)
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
			deliver(r, t[1], harnessFor(members, t[0]), from, msg)
			inboxAppend(r, t[0], from, msg)
		}
		fmt.Printf("· say %s→%s: %s\n", from, to, oneline(msg))
	case "note":
		if len(f) < 4 {
			return members
		}
		from, key, value := f[1], f[2], unb64(f[3])
		notes := loadNotes(r)
		notes[key] = Note{Key: key, Value: value, From: from, At: time.Now().Format("15:04:05")}
		saveNotes(r, notes)
		// A note is recorded context, not a broadcast turn: record it on the
		// channel but do NOT deliver into any pane.
		channelAppend(r, fmt.Sprintf("%s noted %s: %s", from, key, value))
		fmt.Printf("· note %s %s: %s\n", from, key, oneline(value))
	case "join":
		if len(f) < 4 {
			return members
		}
		role, harness, block := f[1], f[2], f[3]
		slice := readBrief(r, role)
		members = append(members, Member{Role: role, Harness: harness, Block: block, Status: "working", Slice: slice})
		saveRoster(r, members)
		channelAppend(r, fmt.Sprintf("%s joined (%s) — %s", role, harness, oneline(slice)))
		fmt.Printf("· join %s (%s) %s\n", role, harness, block)
		// Flush any messages that arrived for this role before it joined.
		if queued := pending[role]; len(queued) > 0 {
			for _, pm := range queued {
				deliver(r, block, harness, pm.from, pm.msg)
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
			deliver(r, t[1], harnessFor(members, t[0]), role, "[done] "+summary)
		}
		fmt.Printf("· done %s: %s\n", role, oneline(summary))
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
		fmt.Printf("· status %s %s\n", role, state)
	default:
		fmt.Printf("· ignored: %s\n", line)
	}
	return members
}

// drainChunk accumulates one `chunk <msgid> <seq> <total> <b64>` frame. When all
// `total` parts of a msgid have arrived it reconstructs the original framed line
// and feeds it back through drainLine, so a chunked message is processed exactly
// as if it had arrived whole. Out-of-order and duplicate seqs are safe (parts is
// keyed by seq); a bad or inconsistent frame is dropped without corrupting the
// buffer, which is also bounded (see boundChunks).
func drainChunk(r Run, members []Member, pending map[string][]pendingMsg, chunks map[string]*chunkReasm, f []string, line string) []Member {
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
		fmt.Printf("· chunk: bad frame %q\n", oneline(line))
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
		fmt.Printf("· chunk %s complete (%d parts, %d bytes)\n", id, st.total, sb.Len())
		return drainLine(r, members, pending, chunks, sb.String())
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
