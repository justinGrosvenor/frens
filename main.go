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
	"bufio"
	"crypto/rand"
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
	"strconv"
	"strings"
	"syscall"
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
	if err := os.WriteFile(filepath.Join(runDir(r.Run), "run.json"), b, 0o644); err != nil {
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
	if err := os.WriteFile(rosterPath(r), b, 0o644); err != nil {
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
	if err := os.WriteFile(notesPath(r), b, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "frens: writing notes.json failed: %v\n", err)
	}
}

func channelAppend(r Run, line string) {
	f, err := os.OpenFile(channelPath(r), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "frens: channel append failed: %v\n", err)
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("15:04:05"), line)
}

func inboxAppend(r Run, role, from, msg string) {
	p := filepath.Join(runDir(r.Run), "inbox", role+".log")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s: %s\n", time.Now().Format("15:04:05"), from, msg)
}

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

// ---- fork ------------------------------------------------------------------

var forkDirs = map[string]string{
	"l": "left", "r": "right", "u": "above", "d": "below",
	"left": "left", "right": "right", "up": "above", "down": "below",
}

func cmdFork(args []string) {
	pos, _ := parse(args)
	if len(pos) == 0 {
		die("usage: %s", usage["fork"])
	}
	placement, ok := forkDirs[strings.ToLower(pos[0])]
	if !ok {
		die("unknown direction %q (use left/right/up/down)", pos[0])
	}
	prompt := pos[1:]

	me := env("REX_FORK_BLOCK")
	if me == "" {
		me = env("REX_BLOCK")
	}
	if me == "" {
		die("$REX_BLOCK is not set — run inside a Rex pane")
	}
	cwd, _ := os.Getwd()

	var cmd []string
	var how, agent string
	if sid := env("CLAUDE_CODE_SESSION_ID"); sid != "" {
		agent, cmd, how = "claude", []string{"claude", "--resume", sid, "--fork-session"}, "session "+sid
	} else {
		// one call to find out what this pane runs
		var p struct {
			Foreground struct {
				Argv0 string `json:"argv0"`
			} `json:"foreground"`
		}
		if err := json.Unmarshal([]byte(rexOut("block", "call", "-b", me, "process")), &p); err != nil {
			die("could not read this pane's process: %v", err)
		}
		switch p.Foreground.Argv0 {
		case "codex":
			agent, cmd, how = "codex", []string{"codex", "fork", "--last"}, "most recent in cwd (--last)"
		case "claude":
			agent, cmd, how = "claude", []string{"claude", "--continue", "--fork-session"}, "most recent in cwd (--continue)"
		default:
			die("this pane runs %q, not Claude Code or Codex", p.Foreground.Argv0)
		}
	}
	cmd = append(cmd, prompt...)

	ratio := env("REX_FORK_RATIO")
	if ratio == "" {
		ratio = "50"
	}
	sa := []string{"split", "-b", me, "--split=" + placement, "--ratio", ratio, "-c", cwd, "--json", "--"}
	sa = append(sa, cmd...)
	o := rexSplitJSON(sa...)
	nb := "?"
	if len(o.BlockIDs) > 0 {
		nb = o.BlockIDs[0]
	}
	fmt.Printf("Forked this %s session (%s) into a new pane %s (%s).\n", agent, how, placement, nb)
}

// ---- init ------------------------------------------------------------------

func genID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%x", time.Now().Format("0102-1504"), b)
}

func selfBin() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return "frens"
}

func cmdInit(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "name", "cwd")
	if len(pos) == 0 {
		die("usage: %s", usage["init"])
	}
	goal := pos[0]
	cwd := fl["cwd"]
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	id := genID()
	dir := runDir(id)
	if _, err := os.Stat(dir); err == nil {
		die("run dir %s already exists; retry", dir)
	}
	if err := os.MkdirAll(filepath.Join(dir, "inbox"), 0o755); err != nil {
		die("mkdir run dir: %v", err)
	}
	r := Run{Run: id, Goal: goal, Cwd: cwd}
	_ = os.WriteFile(channelPath(r), nil, 0o644)

	name := fl["name"]
	if name == "" {
		g := goal
		if len(g) > 28 {
			g = g[:28]
		}
		name = "frens: " + g
	}

	win := rexSplitJSON("window", "new", name, "-c", cwd, "--json", "--",
		"tail", "-n", "+1", "-F", channelPath(r))
	r.Window = win.WindowID
	r.ChannelBlock = firstBlock(win, "channel pane")

	hub := rexSplitJSON("split", "-b", r.ChannelBlock, "--split=below", "--ratio", "28",
		"-c", cwd, "--label", "hub", "--json", "--",
		selfBin(), "hub-drain", "--run", id)
	r.HubBlock = firstBlock(hub, "hub pane")
	r.LeadBlock = env("REX_BLOCK")

	saveRun(r)
	saveRoster(r, nil)
	_ = os.WriteFile(currentPath(), []byte(id), 0o644)
	channelAppend(r, "lead opened the team — goal: "+goal)

	fmt.Printf("run:     %s\n", id)
	fmt.Printf("goal:    %s\n", goal)
	fmt.Printf("tab:     %s  (Channel %s, hub %s)\n", r.Window, r.ChannelBlock, r.HubBlock)
	fmt.Printf("lead:    %s\n", r.LeadBlock)
	fmt.Println("next: frens add <role> --brief \"<slice>\"  for each teammate")
}

// ---- add -------------------------------------------------------------------

// launchArgv builds the command that starts a fren of the given harness, seeded
// with its opening brief. approvals "auto" launches the agent non-blocking — no
// human approval prompts, since a fren works unattended in a known cwd; "manual"
// leaves the harness's normal in-pane prompts.
func launchArgv(harness, approvals, brief string) ([]string, error) {
	switch harness {
	case "cc", "claude":
		a := []string{"claude"}
		if approvals == "auto" {
			// --dangerously-skip-permissions, NOT --permission-mode
			// bypassPermissions: only this also clears the one-time
			// "trust this folder?" gate a fren hits in a fresh cwd, which
			// otherwise stalls an auto team before it does anything.
			a = append(a, "--dangerously-skip-permissions")
		}
		return append(a, brief), nil
	case "codex":
		// -c shell_environment_policy.inherit=all: codex's default policy does NOT
		// pass the parent process env into model-generated shell commands, so a
		// fren's FRENS_ME/FRENS_RUN never reach `frens say`/`done`/`note` and it
		// misidentifies itself (resolveFrom falls through to "lead"). inherit=all
		// propagates them, and our FRENS_*/REX_* vars don't match codex's default
		// secret excludes. In both modes — identity is independent of approvals.
		a := []string{"codex", "-c", "shell_environment_policy.inherit=all"}
		if approvals == "auto" {
			// danger-full-access, NOT workspace-write: workspace-write sandboxes the
			// fren away from the Rex unix socket, so `frens say`/`done` can't reach
			// the hub at all. It does not govern env inheritance (that is the policy
			// above). danger-full-access is codex's parity of claude's
			// --dangerously-skip-permissions for an unattended, trusted fren.
			a = append(a, "--ask-for-approval", "never", "--sandbox", "danger-full-access")
		}
		return append(a, brief), nil
	case "opencode":
		// Verified against opencode 1.19.6. Needs provider creds (`opencode auth`)
		// configured to actually run. auto: the non-interactive agent loop with
		// --auto (auto-approve permissions). manual: the TUI seeded with --prompt,
		// where you approve in-pane.
		if approvals == "auto" {
			return []string{"opencode", "run", "--auto", brief}, nil
		}
		return []string{"opencode", "--prompt", brief}, nil
	case "sh":
		return []string{"bash"}, nil
	default:
		return nil, fmt.Errorf("unknown harness %q (cc|claude|codex|opencode|sh)", harness)
	}
}

func briefing(r Run, role, slice string) string {
	b := fmt.Sprintf(`You are "%s", one agent on a "frens" team led by another agent (the PM).
Shared goal: %s

YOUR SLICE: %s

You are working in: %s  — stay in this directory.

Coms (the `+"`frens`"+` CLI is on PATH; you are FRENS_ME=%s in run %s, so no flags needed):
  frens log                        read the shared channel — do this first
  frens roster                     teammates + the lead (may be sparse until others are added)
  frens say <role|all|lead> "msg"  message a teammate / everyone / the lead (quote the message)
  frens done "summary"             when your slice is complete AND you have verified it

Messages from a teammate or the PM arrive in your input prefixed "[frens X → you]";
treat each as a request or reply and answer over `+"`frens say`"+`. A line starting
"[done] …" means that teammate finished. Work only your slice, coordinate shared
boundaries on the channel, and post progress and blockers. Start with `+"`frens log`"+`
and `+"`frens roster`"+`, then begin.`, role, r.Goal, slice, r.Cwd, role, r.Run)

	// A fren added later inherits the team's shared context: fold in the notes
	// board as a short TEAM NOTES block. Omit it entirely when there are none.
	if notes := loadNotes(r); len(notes) > 0 {
		keys := make([]string, 0, len(notes))
		for k := range notes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteString("\n\nTEAM NOTES:")
		for _, k := range keys {
			sb.WriteString(fmt.Sprintf("\n  %s: %s", k, notes[k].Value))
		}
		b += sb.String()
	}
	return b
}

// seedClaudeTrust marks cwd as trusted in ~/.claude.json so a freshly spawned
// Claude Code fren does not stall on the folder-trust dialog (which
// --dangerously-skip-permissions does NOT reliably clear). Best effort: any
// missing file, parse error or write error is skipped silently, so claude just
// shows the gate as before. Only the one key changes; every other field
// round-trips, and UseNumber keeps large integers (timestamps) from being
// rewritten in float/exponent form.
func seedClaudeTrust(cwd string) {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	path := filepath.Join(home(), ".claude.json")
	f, err := os.Open(path)
	if err != nil {
		return // no config yet; claude handles first-run trust itself
	}
	var top map[string]any
	dec := json.NewDecoder(f)
	dec.UseNumber()
	decErr := dec.Decode(&top)
	f.Close()
	if decErr != nil || top == nil {
		return
	}
	projects, _ := top["projects"].(map[string]any)
	if projects == nil {
		projects = map[string]any{}
		top["projects"] = projects
	}
	proj, _ := projects[abs].(map[string]any)
	if proj == nil {
		proj = map[string]any{}
		projects[abs] = proj
	}
	if v, ok := proj["hasTrustDialogAccepted"].(bool); ok && v {
		return // already trusted; leave the file untouched
	}
	proj["hasTrustDialogAccepted"] = true
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".frens.tmp"
	if os.WriteFile(tmp, out, 0o600) != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func cmdAdd(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "harness", "approvals", "brief", "cwd", "split", "ratio", "run")
	if len(pos) == 0 {
		die("usage: %s", usage["add"])
	}
	role := pos[0]
	mustToken("role", role)
	if role == "all" || role == "lead" {
		die("role %q is reserved (it is a routing word); pick another name", role)
	}
	r := loadRun(fl["run"])
	for _, m := range loadRoster(r) {
		if m.Role == role {
			die("role %q is already on the team", role)
		}
	}
	harness := fl["harness"]
	if harness == "" {
		harness = "cc"
	}
	approvals := fl["approvals"]
	if approvals == "" {
		approvals = "auto"
	}
	if approvals != "auto" && approvals != "manual" {
		if approvals == "pm" {
			die("--approvals pm is not built yet; use auto or manual")
		}
		die("unknown --approvals %q (auto|manual)", approvals)
	}
	slice := fl["brief"]
	if slice == "" {
		slice = "(no slice specified; coordinate with the PM over the channel)"
	}
	cwd := fl["cwd"]
	if cwd == "" {
		cwd = r.Cwd
	}
	// The brief no longer rides the join frame (it could exceed the push-frame
	// limit); store it as a file the drain reads into the roster. The fren's
	// actual prompt still goes through the harness argv below, unframed.
	if err := os.MkdirAll(briefsDir(r), 0o755); err != nil {
		die("could not create briefs dir: %v", err)
	}
	if err := os.WriteFile(briefPath(r, role), []byte(slice), 0o644); err != nil {
		die("could not write brief file: %v", err)
	}
	// Pre-accept the folder-trust gate for a Claude Code fren so it does not
	// stall on the "trust this folder?" dialog in its cwd.
	if harness == "cc" || harness == "claude" {
		seedClaudeTrust(cwd)
	}
	ratio := fl["ratio"]
	if ratio == "" {
		ratio = "50"
	}

	anchor := r.ChannelBlock
	dir := "right"
	if r.LastBlock != "" {
		anchor = r.LastBlock
	}
	if fl["split"] != "" {
		d, ok := forkDirs[strings.ToLower(fl["split"])]
		if !ok {
			die("unknown --split %q (left|right|up|down)", fl["split"])
		}
		dir = d
	}

	launch, err := launchArgv(harness, approvals, briefing(r, role, slice))
	if err != nil {
		die("%v", err)
	}

	sa := []string{"split", "-b", anchor, "--split=" + dir, "--ratio", ratio, "-c", cwd,
		"--label", role,
		"--env", "FRENS_ME=" + role,
		"--env", "FRENS_RUN=" + r.Run,
		"--env", "FRENS_HUB_BLOCK=" + r.HubBlock,
		"--json", "--"}
	sa = append(sa, launch...)
	o := rexSplitJSON(sa...)
	block := firstBlock(o, "fren pane")
	r.LastBlock = block
	saveRun(r)

	push(r, fmt.Sprintf("join %s %s %s", role, harness, block))
	fmt.Printf("added %s (%s, approvals=%s) in pane %s\n", role, harness, approvals, block)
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

// ---- log / roster / end / rm / runs ---------------------------------------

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
	fmt.Printf("run:  %s\ngoal: %s\ntab:  %s  channel:%s  hub:%s  lead:%s\n",
		r.Run, r.Goal, r.Window, r.ChannelBlock, r.HubBlock, r.LeadBlock)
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

func cmdEnd(args []string) {
	_, fl := parse(args)
	mustFlags(fl, "run")
	r := loadRun(fl["run"])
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
	if json.Unmarshal(b, &r) == nil && r.Window != "" {
		_ = exec.Command("rex", "window", "close", r.Window).Run() // best effort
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

// ---- main ------------------------------------------------------------------

var usage = map[string]string{
	"fork":   "frens fork <left|right|up|down> [prompt...]",
	"init":   "frens init \"<goal>\" [--name NAME] [--cwd DIR]",
	"add":    "frens add <role> [--harness cc|claude|codex|opencode|sh] [--approvals auto|manual] [--brief TEXT] [--cwd DIR] [--split left|right|up|down] [--ratio N] [--run ID]",
	"say":    "frens say <role|all|lead> <message...> [--from WHO] [--run ID]   (quote the message)",
	"done":   "frens done <summary...> [--run ID]",
	"note":   "frens note <key> <value...> [--run ID]   (key matches [A-Za-z0-9_-])",
	"recall": "frens recall [key] [--run ID]",
	"put":    "frens put [file] [--run ID]   (reads stdin when no file given)",
	"get":    "frens get <mem:id|id> [--run ID]",
	"log":    "frens log [--tail N] [--run ID]",
	"roster": "frens roster [--run ID]",
	"end":    "frens end [--run ID]",
	"rm":     "frens rm <run-id>",
	"runs":   "frens runs",
}

var order = []string{"fork", "init", "add", "say", "done", "note", "recall", "put", "get", "log", "roster", "end", "rm", "runs"}

func printAllUsage() {
	fmt.Println("frens — agent teams for Rex")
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
	case "roster":
		cmdRoster(args)
	case "end":
		cmdEnd(args)
	case "rm":
		cmdRm(args)
	case "runs":
		cmdRuns(args)
	case "hub-drain":
		cmdHubDrain(args)
	default:
		die("unknown subcommand %q (run `frens -h`)", sub)
	}
}
