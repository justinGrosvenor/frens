package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// ---- log / roster: human-facing rendering --------------------------------

func cmdLog(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "tail", "run")
	r := loadRun(fl["run"])
	b, err := os.ReadFile(channelPath(r))
	if err != nil || len(b) == 0 {
		fmt.Println("(channel empty)")
		return
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if t := fl["tail"]; t != "" {
		n, err := strconv.Atoi(t)
		if err != nil || n < 1 {
			die("--tail wants a positive integer (got %q)", t)
		}
		if n < len(lines) {
			lines = lines[len(lines)-n:]
		}
	}
	fmt.Println(strings.Join(lines, "\n"))
}

func cmdRoster(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "run")
	r := loadRun(fl["run"])
	panes := "feed:" + r.HubBlock
	if r.ChannelBlock != r.HubBlock {
		panes = "channel:" + r.ChannelBlock + "  hub:" + r.HubBlock
	}
	fmt.Printf("run:  %s\ngoal: %s\ntab:  %s  %s  lead:%s\n", r.Run, r.Goal, r.Window, panes, r.LeadBlock)
	m := loadRoster(r)
	if len(m) == 0 {
		fmt.Println("(no teammates yet)")
		return
	}
	fmt.Printf("  %-12s %-7s %-8s %s\n", "ROLE", "HARNESS", "STATUS", "PANE")
	for _, x := range m {
		fmt.Printf("  %-12s %-7s %-8s %s\n     slice: %s\n", x.Role, x.Harness, x.Status, x.Block, oneline(x.Slice))
	}
}

// ---- team console: the coloured `frens channel` view ----------------------
//
// Hand-rolled ANSI, stdlib only — no markdown engine. The view is READ-ONLY: it
// never writes run state, it only reads channel.log + roster.json and paints
// them. All colour flows through paint(), so NO_COLOR (or any non-TTY caller)
// disables every escape by flipping one bool and the layout stays identical.

// stampWidth is the visible width of the time-of-day ("15:04:05") that the
// coloured view shows in its gutter. channelAppend now stores a full dated stamp
// (stampLayout), but formatChannelLine renders only the time part, so this width
// is unchanged; the header indents its roster rows by the same gutter so the
// role column lines up under the body's role column.
const stampWidth = 8

func stampGutter() string { return strings.Repeat(" ", stampWidth+2) }

// paint wraps s in the given SGR colour codes when color is on. With color off
// (NO_COLOR / non-TTY), or an empty string, or no codes, it returns s untouched
// — which is what keeps formatChannelLine a pure function of its arguments.
func paint(s string, color bool, codes ...int) string {
	if !color || s == "" || len(codes) == 0 {
		return s
	}
	var b strings.Builder
	b.WriteString("\x1b[")
	for i, c := range codes {
		if i > 0 {
			b.WriteByte(';')
		}
		b.WriteString(strconv.Itoa(c))
	}
	b.WriteByte('m')
	b.WriteString(s)
	b.WriteString("\x1b[0m")
	return b.String()
}

func dim(s string, color bool) string { return paint(s, color, 2) }

// colorEnabled is the one impure colour decision: honour NO_COLOR. cmdChannel
// resolves it once and passes the bool down into the pure formatter.
func colorEnabled() bool { return os.Getenv("NO_COLOR") == "" }

// roleColWidth is the width to pad the role column to: the longest role on the
// team, with a small floor so a bare/empty team still reads as a column.
func roleColWidth(members []Member) int {
	w := 6
	for _, m := range members {
		if len(m.Role) > w {
			w = len(m.Role)
		}
	}
	return w
}

// roleCol renders a role name in its stable per-agent colour, padded to width,
// plus a two-space separator. blankCol is the same total width with no name, so
// role-less rows (system notes) keep the message column aligned.
func roleCol(role string, width int, color bool) string {
	name := role
	if n := width - len(role); n > 0 {
		name += strings.Repeat(" ", n)
	}
	return paint(name, color, roleColor(role)) + "  "
}

func blankCol(width int) string {
	if width < 0 {
		width = 0
	}
	return strings.Repeat(" ", width+2)
}

// targetTag colours a `say` target: a broadcast ("all") is bold, the lead and
// any named role take that role's stable colour.
func targetTag(to string, color bool) string {
	if to == "all" {
		return paint("all", color, 1)
	}
	return paint(to, color, roleColor(to))
}

// splitStamp is the ONE parser for the record stamp channelAppend/inboxAppend
// write (stampLayout, defined in main.go). It peels a leading "[<stamp>] "
// prefix, returning the parsed instant, the remaining body, and ok. EVERY
// channel.log reader routes through it, so the stamp shape lives in exactly one
// place and no future change can miss a reader:
//   - the coloured view (formatChannelLine) uses t for the gutter,
//   - stripStamp (attention.go) feeds authoredBy/waitMatch the record body,
//   - recentMatch (attention.go) uses t for the --recent window.
//
// The bracket content is parsed in time.Local, matching the writer's local
// time.Now(), so now.Sub(t) is a true wall-clock age (see withinWindow). A line
// whose bracket content is not a stampLayout instant — a bare body, a stamp-less
// "[done:role] …" marker, or a legacy time-only "[HH:MM:SS] " line left by an
// older binary in a mixed file — comes back as (zero, line, false): every caller
// then treats it as un-stamped (body kept whole, never "recent", gutter omitted)
// and nothing slices or Atois a short token. That safe degradation is the
// whole-tree backward-compatibility floor.
func splitStamp(line string) (t time.Time, body string, ok bool) {
	if strings.HasPrefix(line, "[") {
		if i := strings.Index(line, "] "); i > 0 {
			if parsed, err := time.ParseInLocation(stampLayout, line[1:i], time.Local); err == nil {
				return parsed, line[i+2:], true
			}
		}
	}
	return time.Time{}, line, false
}

// splitActor peels the leading actor (the first whitespace-delimited token) from
// a body, returning it and the remainder (which keeps its leading space). Roles
// are [A-Za-z0-9_-] — never spaces — so the actor is unambiguous and the event
// token is whatever immediately follows it. That is what lets a "→", "joined ("
// or "noted " buried inside a message, slice or note value stay plain text
// instead of being mistaken for the line's event.
func splitActor(body string) (actor, rest string) {
	if i := strings.IndexByte(body, ' '); i >= 0 {
		return body[:i], body[i:]
	}
	return body, ""
}

// clipSummary folds whitespace, including the newline markers stored by oneline.
func clipSummary(s string) string {
	line := strings.Join(strings.Fields(strings.ReplaceAll(s, " ⏎ ", " ")), " ")
	chars := []rune(line)
	if len(chars) <= 100 {
		return line
	}
	return strings.TrimRight(string(chars[:99]), " ") + "…"
}

// formatChannelLine renders ONE raw channel.log line as a coloured, aligned
// console row. It is PURE: the result depends only on (line, width, color) — no
// env, no I/O — so qa can assert it with color=false (plain, no escapes) and
// color=true (ANSI) and get deterministic output.
//
//	line  — a raw channel.log line, normally "[HH:MM:SS] <body>" (a bare
//	        <body> with no timestamp is also accepted, gutter omitted).
//	width — the role-name column width to pad to, so every role aligns.
//	color — false strips every ANSI escape (NO_COLOR / non-TTY); true emits them.
//
// Recognised body shapes (see drainLine/channelAppend for the authoritative
// producers):
//
//	<from> → <to>: <msg>                 a say
//	<role> joined (<harness>) — <slice>  a join
//	<role> noted <key>: <value>          a note
//	[done:<role>] <summary>              a done
//	(held …) / (delivered …)             system notes (dimmed)
//	lead opened the team — goal: …       the opening line
//	chunk <msgid> <seq> <total> <b64>    a stray transport frame (collapsed)
func formatChannelLine(line string, width int, color bool) string {
	t, body, ok := splitStamp(line)
	left := ""
	if ok {
		// The stored stamp is dated (stampLayout); this coloured view renders only
		// the time part so the gutter stays stampWidth-narrow and aligned, while the
		// raw channel.log line keeps the full date (that is what `frens log` prints).
		left = dim(t.Format("15:04:05"), color) + "  "
	}

	// Anchored shapes first (they have no leading actor token), then shapes
	// discriminated by the event token immediately after the actor. Matching on
	// the post-actor token — never a bare Contains — is what keeps a "→",
	// "joined (" or "noted " inside a message/slice/value from being misread.
	actor, rest := splitActor(body)
	switch {
	case strings.HasPrefix(body, "("):
		// System note: held / delivered / any parenthetical. No role; dimmed.
		return left + blankCol(width) + dim(body, color)

	case strings.HasPrefix(body, "[done:"):
		role, summary := "", body
		if i := strings.IndexByte(body, ']'); i > 0 {
			role = strings.TrimPrefix(body[:i], "[done:")
			summary = strings.TrimSpace(body[i+1:])
		}
		return left + roleCol(role, width, color) + paint("✓ done", color, 1, 32) + "  " + summary

	case strings.HasPrefix(body, "lead opened the team"):
		message := strings.TrimPrefix(body, "lead ")
		const prefix = "opened the team — goal: "
		if goal, ok := strings.CutPrefix(message, prefix); ok {
			message = prefix + clipSummary(goal)
		}
		return left + roleCol("lead", width, color) + message

	case strings.HasPrefix(rest, " → "):
		// A say: rest = " → <to>: <msg>". Split on the FIRST ": " so a message
		// that itself contains "→" or ": " survives intact.
		r2 := rest[len(" → "):]
		to, msg := r2, ""
		if j := strings.Index(r2, ": "); j >= 0 {
			to, msg = r2[:j], r2[j+2:]
		}
		return left + roleCol(actor, width, color) + dim("→", color) + " " + targetTag(to, color) + "  " + msg

	case strings.HasPrefix(rest, " joined ("):
		// A join: rest = " joined (<harness>) — <slice>".
		detail := strings.TrimPrefix(rest, " joined ")
		if harness, slice, ok := strings.Cut(detail, ") — "); ok {
			detail = harness + ") — " + clipSummary(slice)
		}
		return left + roleCol(actor, width, color) + dim("joined ", color) + detail

	case strings.HasPrefix(rest, " noted "):
		// A note: rest = " noted <key>: <value>".
		return left + roleCol(actor, width, color) + dim("noted ", color) + strings.TrimPrefix(rest, " noted ")

	case actor == "chunk":
		// Defensive: transport chunk frames are reassembled by the drain and
		// never reach channel.log. If one ever slips through, collapse it to a
		// dim marker rather than dump the base64 payload into the view.
		f := strings.Fields(body)
		marker := "chunk"
		if len(f) >= 4 {
			marker = fmt.Sprintf("chunk %s %s/%s", f[1], f[2], f[3])
		}
		return left + blankCol(width) + dim("⋯ "+marker, color)

	default:
		return left + blankCol(width) + body
	}
}

// statusTag colours a roster status: done is green, a stalled/error-ish status
// red, anything else (working, …) is left plain so "working" doesn't shout.
func statusTag(status string, color bool) string {
	switch status {
	case "done":
		return paint(status, color, 32)
	case "stalled", "error", "blocked":
		return paint(status, color, 31)
	default:
		return status
	}
}

// renderChannelHeader prints the roster/status header: each member in its role
// colour, with harness and status, aligned under the body's role column.
func renderChannelHeader(r Run, members []Member, width int, color bool) {
	fmt.Println(paint(fmt.Sprintf("frens channel — %s", r.Run), color, 1))
	if r.Goal != "" {
		fmt.Println(dim("goal: "+clipSummary(r.Goal), color))
	}
	if len(members) == 0 {
		fmt.Println(dim("(no teammates yet)", color))
	}
	for _, m := range members {
		fmt.Printf("%s%s%-8s %s\n", stampGutter(), roleCol(m.Role, width, color), m.Harness, statusTag(m.Status, color))
	}
	fmt.Println(dim(strings.Repeat("─", 56), color))
}

// cmdChannel renders the run's channel as a coloured, aligned console: a
// roster/status header followed by the per-line formatted body. Read-only —
// it only reads channel.log + roster.json. Honours --tail N like cmdLog.
func cmdChannel(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "tail", "run")
	r := loadRun(fl["run"])
	color := colorEnabled()
	members := loadRoster(r)
	width := roleColWidth(members)

	renderChannelHeader(r, members, width, color)

	b, err := os.ReadFile(channelPath(r))
	if err != nil || len(b) == 0 {
		fmt.Println(dim("(channel empty)", color))
		return
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if t := fl["tail"]; t != "" {
		n, err := strconv.Atoi(t)
		if err != nil || n < 1 {
			die("--tail wants a positive integer (got %q)", t)
		}
		if n < len(lines) {
			lines = lines[len(lines)-n:]
		}
	}
	for _, ln := range lines {
		fmt.Println(formatChannelLine(ln, width, color))
	}
}

// roleColor maps a role to a stable ANSI colour code so each agent keeps one
// colour across the whole run. Pure and deterministic: same role → same code.
// Returns an SGR foreground code from a fixed 12-colour palette (31–36, 91–96).
func roleColor(role string) int {
	h := 0
	for _, c := range role {
		h = h*31 + int(c)
	}
	if h < 0 {
		h = -h
	}
	palette := []int{31, 32, 33, 34, 35, 36, 91, 92, 93, 94, 95, 96}
	return palette[h%len(palette)]
}
