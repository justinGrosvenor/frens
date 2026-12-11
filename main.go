// frens — launch and coordinate a team of live agent panes in Rex.
//
// The launching session is the PM: it decomposes a goal, spawns teammates
// (each a real, user-visible agent pane), and coordinates them over a shared
// channel. Unlike headless subagents, every fren is a pane you can click into.
//
// Coms are push-based and harness-agnostic: a client never writes shared state
// directly. It pushes a framed line into the hub's intake pane with `rex send`
// (which Rex routes to any pane on any tailnet host), and a single-writer hub
// drain folds it into state and delivers to targets. Only *launching* an agent
// with an opening briefing is harness-specific (see the harness switch in add).
//
// Subcommands (run `frens <cmd> -h` for usage):
//
//	fork <left|right|up|down> [prompt]   fork THIS session into a new pane
//	init "<goal>" [--name N] [--cwd D]   open a team tab (Channel + hub panes)
//	add <role> [--harness cc|claude|codex|opencode|sh] [--approvals auto|manual] [--brief T] ...
//	say <role|all|lead> "<msg>" [--from W] [--run ID]
//	done "<summary>" [--run ID]
//	note <key> <value...> [--run ID]     record a shared team note (hub-owned)
//	recall [key] [--run ID]              read the team notes board
//	put [file] [--run ID]                spool a payload, print its mem:<id> handle
//	get <mem:id|id> [--run ID]           write a spooled payload to stdout
//	log [--tail N] [--run ID]
//	roster [--run ID]
//	end [--run ID]       |  rm <id>  |  runs
//	hub-drain --run ID                   (internal: the single-writer coordinator)
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---- small helpers ---------------------------------------------------------

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "frens: "+format+"\n", a...)
	os.Exit(1)
}

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		die("no home dir: %v", err)
	}
	return h
}

func root() string            { return filepath.Join(home(), ".frens") }
func runDir(id string) string { return filepath.Join(root(), id) }
func currentPath() string     { return filepath.Join(root(), "current") }

// rexOut runs `rex args...`, returning stdout. Dies on failure.
func rexOut(args ...string) string {
	cmd := exec.Command("rex", args...)
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if msg == "" {
			// exec couldn't even start the process (e.g. rex not on PATH):
			// both buffers are empty, so surface the real error instead of a
			// blank reason — the most common first-run failure.
			msg = err.Error()
		}
		die("rex %s failed: %s", strings.Join(args, " "), msg)
	}
	return out.String()
}

// rexTry runs rex like rexOut but RETURNS the error instead of dying, for
// callers that must survive a failed invocation. Delivering to a pane that has
// closed, or that lives on a host the local rex server can't reach, must never
// take down the single-writer hub — one dead endpoint can't be allowed to brick
// the whole team's coordination.
func rexTry(args ...string) (string, error) {
	cmd := exec.Command("rex", args...)
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("rex %s failed: %s", strings.Join(args, " "), msg)
	}
	return out.String(), nil
}

type splitOut struct {
	BlockIDs []string `json:"block_ids"`
	WindowID string   `json:"window_id"`
}

func rexSplitJSON(args ...string) splitOut {
	raw := rexOut(args...)
	var o splitOut
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		die("parsing rex json (%v): %s", err, strings.TrimSpace(raw))
	}
	return o
}

// firstBlock returns o.BlockIDs[0] or dies with a clear message — rex can
// return valid JSON with an empty block_ids array, which would otherwise panic.
func firstBlock(o splitOut, what string) string {
	if len(o.BlockIDs) == 0 {
		die("rex returned no block id for %s", what)
	}
	return o.BlockIDs[0]
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
func unb64(s string) string {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return ""
	}
	return string(b)
}

// payloadID is the content address of a payload: the first 12 hex chars of its
// SHA-256. Pure and deterministic — identical bytes always map to the same id,
// which is what makes the spool safe to write without the single-writer hub.
func payloadID(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

func env(k string) string { return os.Getenv(k) }

// parse splits args into positionals and flags. It understands `--key value`,
// `--key=value`, bool flags (named in bools, set to "true"), and a bare `--`
// end-of-options marker after which everything is positional. A `--key` whose
// next arg is itself a `--flag` takes no value (empty) instead of swallowing it.
func parse(args []string, bools ...string) ([]string, map[string]string) {
	bset := map[string]bool{}
	for _, b := range bools {
		bset[b] = true
	}
	var pos []string
	fl := map[string]string{}
	endOpts := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if endOpts || !strings.HasPrefix(a, "--") {
			pos = append(pos, a)
			continue
		}
		if a == "--" {
			endOpts = true
			continue
		}
		k := a[2:]
		if eq := strings.IndexByte(k, '='); eq >= 0 {
			fl[k[:eq]] = k[eq+1:]
			continue
		}
		if bset[k] {
			fl[k] = "true"
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			fl[k] = args[i+1]
			i++
		} else {
			fl[k] = ""
		}
	}
	return pos, fl
}

// mustFlags dies on any flag key not in allowed — so a typo like --breif fails
// loudly instead of silently dropping the value.
func mustFlags(fl map[string]string, allowed ...string) {
	ok := map[string]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	for k := range fl {
		if !ok[k] {
			die("unknown flag --%s", k)
		}
	}
}

// ---- run state -------------------------------------------------------------

type Run struct {
	Run          string `json:"run"`
	Goal         string `json:"goal"`
	Cwd          string `json:"cwd"`
	Window       string `json:"window"`
	ChannelBlock string `json:"channel_block"`
	HubBlock     string `json:"hub_block"`
	LeadBlock    string `json:"lead_block"`
	LastBlock    string `json:"last_block"`
	Splits       int    `json:"splits"`
}

type Member struct {
	Role    string `json:"role"`
	Harness string `json:"harness"`
	Block   string `json:"block"`
	Status  string `json:"status"`
	Slice   string `json:"slice"`
}

// Note is one entry on the shared notes board: a small piece of recorded team
// context (a decision, a fact, a convention) keyed by name. Hub-owned like the
// roster — folded in by the single-writer drain, never written by a client.
type Note struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	From  string `json:"from"`
	At    string `json:"at"`
}

func resolveRunID(flag string) string {
	if flag != "" {
		return flag
	}
	if v := env("FRENS_RUN"); v != "" {
		return v
	}
	if b, err := os.ReadFile(currentPath()); err == nil {
		return strings.TrimSpace(string(b))
	}
	die("no run specified and no current run (run `frens init` first, or pass --run)")
	return ""
}

func loadRun(flag string) Run {
	id := resolveRunID(flag)
	b, err := os.ReadFile(filepath.Join(runDir(id), "run.json"))
	if err != nil {
		die("unknown run %q: %v", id, err)
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		die("corrupt run.json for %q: %v", id, err)
	}
	return r
}

func saveRun(r Run) {
	b, _ := json.MarshalIndent(r, "", "  ")
	// Atomic: a truncated run.json makes loadRun die() and bricks the whole run.
	if err := atomicWriteFile(filepath.Join(runDir(r.Run), "run.json"), b, 0o644); err != nil {
		die("writing run.json: %v", err)
	}
}

func rosterPath(r Run) string  { return filepath.Join(runDir(r.Run), "roster.json") }
func channelPath(r Run) string { return filepath.Join(runDir(r.Run), "channel.log") }
func notesPath(r Run) string   { return filepath.Join(runDir(r.Run), "notes.json") }

// payloadsDir holds the content-addressed payload spool; payloadPath locates one
// payload by its id. Both are plain run-dir paths, like rosterPath.
func payloadsDir(r Run) string            { return filepath.Join(runDir(r.Run), "payloads") }
func payloadPath(r Run, id string) string { return filepath.Join(payloadsDir(r), id) }

// briefsDir holds each fren's launch brief as a file. A brief rides in cmdAdd's
// harness argv (not frame-limited) and the drain reads it here when recording
// the roster, so a long brief no longer has to fit the push-frame limit.
func briefsDir(r Run) string              { return filepath.Join(runDir(r.Run), "briefs") }
func briefPath(r Run, role string) string { return filepath.Join(briefsDir(r), role+".txt") }

func readBrief(r Run, role string) string {
	b, err := os.ReadFile(briefPath(r, role))
	if err != nil {
		return ""
	}
	return string(b)
}

func loadRoster(r Run) []Member {
	b, err := os.ReadFile(rosterPath(r))
	if err != nil {
		return nil
	}
	var m []Member
	if err := json.Unmarshal(b, &m); err != nil {
		fmt.Fprintf(os.Stderr, "frens: roster.json for %s is corrupt (%v); starting empty\n", r.Run, err)
		return nil
	}
	return m
}

func saveRoster(r Run, m []Member) {
	b, _ := json.MarshalIndent(m, "", "  ")
	// Atomic: the hub rewrites the roster on every join/done/status; a crash
	// mid-rewrite must not truncate it out from under a concurrent `frens roster`.
	if err := atomicWriteFile(rosterPath(r), b, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "frens: writing roster.json failed: %v\n", err)
	}
}

// loadNotes reads the notes board, always returning a non-nil map so callers can
// insert into it directly. Nil/empty-safe like loadRoster: a missing, empty,
// null, or corrupt notes.json yields an empty board rather than a failure.
func loadNotes(r Run) map[string]Note {
	b, err := os.ReadFile(notesPath(r))
	if err != nil {
		return map[string]Note{}
	}
	var m map[string]Note
	if err := json.Unmarshal(b, &m); err != nil {
		fmt.Fprintf(os.Stderr, "frens: notes.json for %s is corrupt (%v); starting empty\n", r.Run, err)
		return map[string]Note{}
	}
	if m == nil {
		return map[string]Note{}
	}
	return m
}

func saveNotes(r Run, m map[string]Note) {
	b, _ := json.MarshalIndent(m, "", "  ")
	// Atomic, for the same reason as saveRoster: never leave a half-written board.
	if err := atomicWriteFile(notesPath(r), b, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "frens: writing notes.json failed: %v\n", err)
	}
}

// stampLayout is the ONE record-stamp format channelAppend/inboxAppend write and
// every channel.log reader parses. It carries the full date (not just a time of
// day), as a single RFC3339-style token with no interior space, so a record is
// anchored to an absolute instant: `frens wait --recent` can no longer read a
// ~24h-old, same-time-of-day line as recent on a multiday run (withinWindow
// compares absolute time now.Sub(t), see attention.go). It is deliberately the
// ONLY place the shape is spelled: the sole parser splitStamp (render.go) does
// time.ParseInLocation against it, and stripStamp, recentMatch, the gated matcher
// and the coloured view all route through that one parser, so no reader can be
// missed when the shape changes. A line that does not parse (a stray or legacy
// time-only line) degrades safely everywhere: splitStamp returns ok=false, the
// body comes back whole, and the record is simply never "recent".
const stampLayout = "2006-01-02T15:04:05"

// channelAppend writes one record to channel.log. channel.log is strictly
// line-oriented — `frens log`, `frens inbox`, and `frens wait`/waitMatch all read
// it one physical line per record — so a body with embedded newlines (a multiline
// `say`, a done summary, a note value) is collapsed through oneline first. Without
// this a multiline say splattered across several physical lines, orphaning the
// continuation lines (no stamp, no role) and letting one of them false-match a
// waiter; the hub frames the body base64 over the wire, so it arrives here whole
// and this is the only place it would otherwise break. oneline keeps every line
// (joined by " ⏎ "), matching how deliver already hands a body to a pane.
func channelAppend(r Run, line string) {
	f, err := os.OpenFile(channelPath(r), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "frens: channel append failed: %v\n", err)
		return
	}
	defer f.Close()
	stamped := fmt.Sprintf("[%s] %s", time.Now().Format(stampLayout), oneline(line))
	fmt.Fprintln(f, stamped)
	// Mirror the line to the hub pane when the hub-drain installed a sink, so that
	// pane reads like `frens channel` (decoded, aligned, coloured) instead of the
	// raw base64 wire frames rex echoes into its stdin. hubDisplay is nil
	// everywhere else (`frens init`, tests), where channelAppend must stay silent on
	// stdout. It is only ever called on the drain's single writer goroutine, so no
	// synchronisation is needed.
	if hubDisplay != nil {
		hubDisplay(stamped)
	}
}

// inboxAppend writes one record to a role's inbox log. Like channel.log the inbox
// is line-oriented — cmdInbox splits on "\n" and advances a per-reader cursor by
// the line count — so a multiline body must stay one physical line, or one message
// would read as several unread entries and skew the cursor. The role/from are
// tokens (no newlines); only msg is free text, so oneline collapses it.
func inboxAppend(r Run, role, from, msg string) {
	p := filepath.Join(runDir(r.Run), "inbox", role+".log")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s: %s\n", time.Now().Format(stampLayout), from, oneline(msg))
}

// ---- say / done ------------------------------------------------------------

// resolveFrom determines a client's own role for the `from`/`by` field of a coms
// frame. Env alone isn't trusted: a fren launched under a restrictive sandbox can
// lose FRENS_ME from its pane env yet still keep its pane's $REX_BLOCK, so we fall
// back to matching that block against the roster. Order: an explicit FRENS_ME
// wins; else the member whose pane is this block; else "lead" (the PM runs outside
// the roster). Pure: no I/O, so it's trivially testable.
func resolveFrom(me, block string, members []Member) string {
	if me != "" {
		return me
	}
	if block != "" {
		for _, m := range members {
			if m.Block == block {
				return m.Role
			}
		}
	}
	return "lead"
}

func cmdSay(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "from", "run")
	if len(pos) < 2 {
		die("usage: %s", usage["say"])
	}
	to := pos[0]
	msg := strings.TrimSpace(strings.Join(pos[1:], " "))
	if msg == "" {
		die("message is empty")
	}
	r := loadRun(fl["run"])
	from := fl["from"]
	if from == "" {
		from = resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	}
	mustToken("to", to)
	mustToken("from", from)
	push(r, fmt.Sprintf("say %s %s %s", from, to, b64(msg)))
	fmt.Printf("%s → %s: queued to hub\n", from, to)
}

func cmdDone(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	if len(pos) == 0 {
		die("usage: %s", usage["done"])
	}
	summary := strings.Join(pos, " ")
	r := loadRun(fl["run"])
	me := resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	push(r, fmt.Sprintf("done %s %s", me, b64(summary)))
	fmt.Printf("%s marked done\n", me)
}

// ---- end / rm / runs ------------------------------------------------------

func cmdEnd(args []string) {
	_, fl := parse(args, "force")
	mustFlags(fl, "run", "force")
	r := loadRun(fl["run"])
	// Run-close collects final acks before teardown: a fren's `frens done` is its
	// final ack, so end waits for every fren to be `done` before closing the tab.
	// --force closes with acks still pending (end is non-destructive — it keeps
	// worktrees — but the gate stops a tab being closed out from under a fren
	// still mid-slice).
	members := loadRoster(r)
	if done, pending := allDone(members); !done && fl["force"] != "true" {
		fmt.Printf("run-close is waiting on final acks from %d fren(s): %s\n", len(pending), strings.Join(pending, ", "))
		fmt.Printf("each should run `frens done \"<summary>\"` when its slice is in; or close anyway:  frens end --run %s --force\n", r.Run)
		return
	}
	if len(members) > 0 {
		fmt.Printf("final acks (%d fren(s)):\n", len(members))
		for _, m := range members {
			fmt.Printf("  %s  %s\n", m.Role, m.Status)
		}
	}
	// end keeps state for review, so it keeps fren worktrees (and their branches)
	// rather than destroying possibly-unmerged work — but it names them and the
	// command to remove them, so they're never a silent orphan.
	if wts := readWorktrees(r); len(wts) > 0 {
		fmt.Printf("kept %d fren worktree(s), branches intact for review:\n", len(wts))
		for _, m := range wts {
			fmt.Printf("  %s  %s  (branch %s)\n", m.role, m.path, m.branch)
		}
		fmt.Printf("reclaim finished ones:  frens cleanup --run %s   (keeps any uncommitted/unpushed work)\n", r.Run)
		fmt.Printf("discard the whole run:  frens rm %s\n", r.Run)
	}
	if r.Window != "" {
		rexOut("window", "close", r.Window)
	}
	if b, err := os.ReadFile(currentPath()); err == nil && strings.TrimSpace(string(b)) == r.Run {
		_ = os.Remove(currentPath())
	}
	fmt.Printf("closed team tab for run %s\n", r.Run)
	fmt.Printf("  re-read its log:  frens log --run %s\n", r.Run)
	fmt.Printf("  delete it:        frens rm %s\n", r.Run)
}

func cmdRm(args []string) {
	pos, _ := parse(args)
	if len(pos) == 0 {
		die("usage: %s", usage["rm"])
	}
	id := pos[0]
	d := runDir(id)
	b, err := os.ReadFile(filepath.Join(d, "run.json"))
	if err != nil {
		die("no such run %q", id)
	}
	var r Run
	if json.Unmarshal(b, &r) == nil {
		// The run is being discarded, so force-remove its worktrees (and delete
		// their branches) before the run dir — the records live there.
		for _, l := range cleanupRunWorktrees(r, true) {
			fmt.Println(l)
		}
		if r.Window != "" {
			_ = exec.Command("rex", "window", "close", r.Window).Run() // best effort
		}
	}
	if err := os.RemoveAll(d); err != nil {
		die("rm run: %v", err)
	}
	if cur, err := os.ReadFile(currentPath()); err == nil && strings.TrimSpace(string(cur)) == id {
		_ = os.Remove(currentPath())
	}
	fmt.Printf("removed run %s\n", id)
}

func cmdRuns(args []string) {
	entries, err := os.ReadDir(root())
	if err != nil {
		fmt.Println("(no runs)")
		return
	}
	cur := ""
	if b, err := os.ReadFile(currentPath()); err == nil {
		cur = strings.TrimSpace(string(b))
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root(), e.Name(), "run.json"))
		if err != nil {
			continue
		}
		var r Run
		if json.Unmarshal(b, &r) != nil {
			continue
		}
		mark := " "
		if r.Run == cur {
			mark = "*"
		}
		fmt.Printf("%s %s  %s  (%d frens)\n", mark, r.Run, r.Goal, len(loadRoster(r)))
	}
}

// ---- notes board + payload spool -------------------------------------------

// cmdNote records a shared team note. Like say/done it only pushes a framed
// line; the single-writer hub folds it into the board (see drainLine), so two
// frens noting at once can't corrupt notes.json.
func cmdNote(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	if len(pos) < 2 {
		die("usage: %s", usage["note"])
	}
	key := pos[0]
	mustToken("key", key)
	value := strings.TrimSpace(strings.Join(pos[1:], " "))
	if value == "" {
		die("note value is empty")
	}
	r := loadRun(fl["run"])
	from := resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	push(r, fmt.Sprintf("note %s %s %s", from, key, b64(value)))
	fmt.Printf("%s noted %s\n", from, key)
}

// cmdRecall reads the notes board directly from the run dir — a client read like
// cmdLog/cmdRoster, never a push. With a key it prints that note's value; with
// none it lists every note.
func cmdRecall(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	r := loadRun(fl["run"])
	notes := loadNotes(r)
	if len(pos) > 0 {
		key := pos[0]
		n, ok := notes[key]
		if !ok {
			die("no note %q", key)
		}
		fmt.Println(n.Value)
		return
	}
	if len(notes) == 0 {
		fmt.Println("(no notes yet)")
		return
	}
	keys := make([]string, 0, len(notes))
	for k := range notes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		n := notes[k]
		fmt.Printf("%s: %s   (from %s)\n", n.Key, n.Value, n.From)
	}
}

// cmdPut spools a payload into the content-addressed store and prints its handle.
// Payloads are immutable + content-addressed, so a direct client write is safe:
// the single-writer rule only governs the ORDERED channel/roster/notes stream
// (which still goes through the hub). Two writers racing on one id write byte-
// identical content, so the result is the same whoever wins.
func cmdPut(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	r := loadRun(fl["run"])
	var data []byte
	var err error
	if len(pos) > 0 {
		data, err = os.ReadFile(pos[0])
		if err != nil {
			die("reading %s: %v", pos[0], err)
		}
	} else {
		data, err = io.ReadAll(os.Stdin)
		if err != nil {
			die("reading stdin: %v", err)
		}
	}
	id := payloadID(data)
	if err := os.MkdirAll(payloadsDir(r), 0o755); err != nil {
		die("mkdir payloads dir: %v", err)
	}
	if err := os.WriteFile(payloadPath(r, id), data, 0o644); err != nil {
		die("writing payload: %v", err)
	}
	fmt.Printf("mem:%s\n", id)
}

// cmdGet writes a spooled payload's raw bytes to stdout. The handle is a bare id
// or a mem:<id>; the mem: prefix is optional and stripped before validation.
func cmdGet(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	if len(pos) == 0 {
		die("usage: %s", usage["get"])
	}
	id := strings.TrimPrefix(pos[0], "mem:")
	if !validToken(id) {
		die("malformed handle %q (want mem:<id> or <id>)", pos[0])
	}
	r := loadRun(fl["run"])
	data, err := os.ReadFile(payloadPath(r, id))
	if err != nil {
		die("no payload for handle %q: %v", pos[0], err)
	}
	if _, err := os.Stdout.Write(data); err != nil {
		die("writing payload to stdout: %v", err)
	}
}

// ---- main ------------------------------------------------------------------

var usage = map[string]string{
	"fork":    "frens fork <left|right|up|down> [prompt...]",
	"init":    "frens init \"<goal>\" [--name NAME] [--cwd DIR]",
	"add":     "frens add <role> [--harness cc|claude|codex|opencode|sh] [--approvals auto|manual] [--brief TEXT] [--worktree] [--cwd DIR] [--split left|right|up|down] [--ratio N] [--account ID] [--model ID] [--host HOST] [--run ID]",
	"say":     "frens say <role|all|lead> <message...> [--from WHO] [--run ID]   (quote the message)",
	"done":    "frens done <summary...> [--run ID]",
	"blocked": "frens blocked [why...] [--run ID]   (raise your hand: set status to blocked + notify lead)",
	"working": "frens working [--run ID]   (clear a blocked status back to working)",
	"inbox":   "frens inbox [--who ROLE] [--peek] [--run ID]   (your unread escalations/dones/blockers; default lead)",
	"wait":    "frens wait [--for done,lead,blocked,gated|any] [--recent [SEC]] [--timeout SEC] [--run ID]   (block until a matching event; --recent also catches one from the last SEC seconds)",
	"gate":    "frens gate <name> [--schema|--rebuild] [--timeout SEC] [--run ID]   (pause at a checkpoint until the PM releases you)",
	"release": "frens release <role> [name] [--run ID]   (PM: clear a fren's gate so it proceeds)",
	"rebuild": "frens rebuild <role> <directive...> [--run ID]   (PM: send a rebuild-from-here directive to a gated fren)",
	"note":    "frens note <key> <value...> [--run ID]   (key matches [A-Za-z0-9_-])",
	"recall":  "frens recall [key] [--run ID]",
	"put":     "frens put [file] [--run ID]   (reads stdin when no file given)",
	"get":     "frens get <mem:id|id> [--run ID]",
	"log":     "frens log [--tail N] [--run ID]",
	"channel": "frens channel [--tail N] [--run ID]   (coloured channel view; dev-console)",
	"roster":  "frens roster [--run ID]",
	"cleanup": "frens cleanup [--run ID] [--role NAME] [--force] [--yes]   (remove finished frens' worktrees, always keeping uncommitted/unpushed work; --role reclaims one fren; --force also deletes removed worktrees' local branches; --force --yes skips the all-done gate)",
	"end":     "frens end [--run ID] [--force]   (collect final acks, then close the team tab; --force closes with acks still pending)",
	"rm":      "frens rm <run-id>",
	"runs":    "frens runs",
	"ostra":   "frens ostra <tasks|watch|steer|takeover|mem> ...   (talk to an external agent control plane; needs OSTRA_CORE_URL)",
}

var order = []string{"fork", "init", "add", "say", "done", "blocked", "working", "note", "recall", "put", "get", "log", "channel", "roster", "inbox", "wait", "gate", "release", "rebuild", "cleanup", "end", "rm", "runs", "ostra"}

func printAllUsage() {
	fmt.Println("frens — agent teams for Rex")
	fmt.Println("  frens --version")
	for _, c := range order {
		fmt.Printf("  %s\n", usage[c])
	}
	fmt.Println("run `frens <cmd> -h` for one command")
}

func hasHelpFlag(args []string) bool {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			return true
		}
		if a == "--" {
			break
		}
	}
	return false
}

func main() {
	if len(os.Args) < 2 {
		printAllUsage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	if sub == "-h" || sub == "--help" || sub == "help" {
		printAllUsage()
		return
	}
	// Answer `frens <cmd> -h` BEFORE dispatch, so asking for help can never run
	// a real, side-effectful command (e.g. `frens add -h` must not spawn a fren).
	if u, ok := usage[sub]; ok && hasHelpFlag(args) {
		fmt.Printf("usage: %s\n", u)
		return
	}

	switch sub {
	case "--version":
		fmt.Println("frens", buildVersion())
	case "fork":
		cmdFork(args)
	case "init":
		cmdInit(args)
	case "add":
		cmdAdd(args)
	case "say":
		cmdSay(args)
	case "done":
		cmdDone(args)
	case "blocked":
		cmdBlocked(args)
	case "working":
		cmdWorking(args)
	case "note":
		cmdNote(args)
	case "recall":
		cmdRecall(args)
	case "put":
		cmdPut(args)
	case "get":
		cmdGet(args)
	case "log":
		cmdLog(args)
	case "channel":
		cmdChannel(args)
	case "roster":
		cmdRoster(args)
	case "cleanup":
		cmdCleanup(args)
	case "inbox":
		cmdInbox(args)
	case "wait":
		cmdWait(args)
	case "gate":
		cmdGate(args)
	case "release":
		cmdRelease(args)
	case "rebuild":
		cmdRebuild(args)
	case "end":
		cmdEnd(args)
	case "rm":
		cmdRm(args)
	case "runs":
		cmdRuns(args)
	case "ostra":
		cmdOstra(args)
	case "hub-drain":
		cmdHubDrain(args)
	default:
		die("unknown subcommand %q (run `frens -h`)", sub)
	}
}
