package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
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

func cmdHubDrain(args []string) {
	_, fl := parse(args)
	r := loadRun(fl["run"])
	members := loadRoster(r)
	pending := map[string][]pendingMsg{} // messages for roles that have not joined yet
	fmt.Printf("frens hub draining run %s — goal: %s\n", r.Run, r.Goal)

	// bufio.Reader (not Scanner): no per-line length cap, and a read error on
	// one line does not have to kill the single writer for the whole team.
	rd := bufio.NewReader(os.Stdin)
	for {
		raw, err := rd.ReadString('\n')
		if line := strings.TrimSpace(raw); line != "" {
			members = drainLine(r, members, pending, line)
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

func drainLine(r Run, members []Member, pending map[string][]pendingMsg, line string) []Member {
	f := strings.Fields(line)
	switch f[0] {
	case "say":
		if len(f) < 4 {
			return members
		}
		from, to, msg := f[1], f[2], unb64(f[3])
		channelAppend(r, fmt.Sprintf("%s → %s: %s", from, to, msg))
		targets := resolveTargets(r, members, to, from)
		if len(targets) == 0 && to != "all" && to != "lead" {
			// The named role is not on the team yet — hold the message and flush
			// it when that role joins, instead of dropping it. A fast fren can
			// address a teammate before the teammate's join frame lands.
			pending[to] = append(pending[to], pendingMsg{from: from, msg: msg})
			channelAppend(r, fmt.Sprintf("(held for %q until it joins)", to))
		}
		for _, t := range targets {
			deliver(t[1], from, msg)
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
				deliver(block, pm.from, pm.msg)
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
		for _, t := range resolveTargets(r, members, "all", role) {
			deliver(t[1], role, "[done] "+summary)
		}
		fmt.Printf("· done %s: %s\n", role, oneline(summary))
	default:
		fmt.Printf("· ignored: %s\n", line)
	}
	return members
}
