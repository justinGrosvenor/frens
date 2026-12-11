package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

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
		case "agy":
			die("agy can resume a conversation but cannot fork it")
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

	// hub-drain can start before Rex returns the window and block IDs.
	saveRun(r)
	win := rexSplitJSON("window", "new", name, "-c", cwd, "--json", "--",
		selfBin(), "hub-drain", "--run", id)
	r.Window = win.WindowID
	r.HubBlock = firstBlock(win, "feed pane")
	r.ChannelBlock = r.HubBlock
	r.LeadBlock = env("REX_BLOCK")

	saveRun(r)
	saveRoster(r, nil)
	_ = os.WriteFile(currentPath(), []byte(id), 0o644)
	channelAppend(r, "lead opened the team — goal: "+goal)

	fmt.Printf("run:     %s\n", id)
	fmt.Printf("goal:    %s\n", goal)
	fmt.Printf("tab:     %s  (feed %s)\n", r.Window, r.HubBlock)
	fmt.Printf("lead:    %s\n", r.LeadBlock)
	fmt.Println("next: frens add <role> --brief \"<slice>\"  for each teammate")
}

// ---- add -------------------------------------------------------------------

// launchArgv builds the command that starts a fren of the given harness, seeded
// with its opening brief. approvals "auto" launches the agent non-blocking — no
// human approval prompts, since a fren works unattended in a known cwd; "manual"
// leaves the harness's normal in-pane prompts.
func launchArgv(harness, approvals, brief, model string) ([]string, error) {
	var a []string
	switch harness {
	case "cc", "claude":
		a = []string{"claude"}
		if approvals == "auto" {
			// --dangerously-skip-permissions, NOT --permission-mode
			// bypassPermissions: only this also clears the one-time
			// "trust this folder?" gate a fren hits in a fresh cwd, which
			// otherwise stalls an auto team before it does anything.
			a = append(a, "--dangerously-skip-permissions")
		}
	case "codex":
		// -c shell_environment_policy.inherit=all: codex's default policy does NOT
		// pass the parent process env into model-generated shell commands, so a
		// fren's FRENS_ME/FRENS_RUN never reach `frens say`/`done`/`note` and it
		// misidentifies itself (resolveFrom falls through to "lead"). inherit=all
		// propagates them, and our FRENS_*/REX_* vars don't match codex's default
		// secret excludes. In both modes — identity is independent of approvals.
		a = []string{"codex", "-c", "shell_environment_policy.inherit=all"}
		if approvals == "auto" {
			// danger-full-access, NOT workspace-write: workspace-write sandboxes the
			// fren away from the Rex unix socket, so `frens say`/`done` can't reach
			// the hub at all. It does not govern env inheritance (that is the policy
			// above). danger-full-access is codex's parity of claude's
			// --dangerously-skip-permissions for an unattended, trusted fren.
			a = append(a, "--ask-for-approval", "never", "--sandbox", "danger-full-access")
		}
	case "agy":
		a = []string{"agy"}
		if approvals == "auto" {
			a = append(a, "--dangerously-skip-permissions")
		}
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
		return nil, fmt.Errorf("unknown harness %q (cc|claude|codex|agy|opencode|sh)", harness)
	}
	if model != "" {
		a = append(a, "--model", model)
	}
	if harness == "agy" {
		// --prompt is one-shot. Keep the composer open for subsequent frens say turns.
		a = append(a, "--prompt-interactive")
	}
	return append(a, brief), nil
}

// accountConfig selects an existing login directory. A named account is
// relative to the destination user's home. Absolute paths are passed through.
func accountConfig(harness, account string) (key, value string) {
	if account == "" {
		return "", ""
	}
	if !filepath.IsAbs(account) {
		mustToken("account", account)
	}
	var dir string
	switch harness {
	case "cc", "claude":
		key, dir = "CLAUDE_CONFIG_DIR", ".claude-"+account
	case "codex":
		key, dir = "CODEX_HOME", ".codex-"+account
	case "opencode":
		key, dir = "XDG_DATA_HOME", filepath.Join(".local", "share", "opencode-"+account)
	default:
		return "FRENS_ACCOUNT", account
	}
	if filepath.IsAbs(account) {
		dir = account
	}
	return key, dir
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
	seedClaudeTrustAt(cwd, home())
}

func seedClaudeTrustAt(cwd, configDir string) {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	path := filepath.Join(configDir, ".claude.json")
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

// splitDirFor picks the default split direction for the nth fren added (0-based),
// reserving the right rail first, then subdividing only the previous agent.
func splitDirFor(n int) string {
	if n == 0 {
		return "left"
	}
	if n%2 == 1 {
		return "below"
	}
	return "right"
}

func cmdAdd(args []string) {
	pos, fl := parse(args, "worktree")
	mustFlags(fl, "harness", "approvals", "brief", "cwd", "split", "ratio", "run", "account", "model", "host", "worktree")
	for _, k := range []string{"account", "model", "host"} {
		if v, ok := fl[k]; ok && v == "" {
			die("--%s requires a value", k)
		}
	}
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
	if harness == "agy" && fl["account"] != "" {
		die("agy does not support --account; use agy login on the destination host")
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
	// --worktree gives this fren its own branch + checkout (so N frens can open N
	// PRs without colliding). It is local to this host, so it can't ride --host.
	// The fren's cwd becomes the worktree; teardown is recorded for end/rm/cleanup.
	if fl["worktree"] == "true" {
		if fl["host"] != "" {
			die("--worktree is local-only; it can't be combined with --host")
		}
		repoRoot, err := repoInfo(cwd)
		if err != nil {
			die("--worktree needs a git repo: %v", err)
		}
		wtPath, branch := worktreePlan(root(), r.Run, role)
		if err := createWorktree(repoRoot, wtPath, branch); err != nil {
			die("could not create worktree for %s: %v", role, err)
		}
		recordWorktree(r, role, wtPath, branch, repoRoot)
		cwd = wtPath
		fmt.Printf("worktree: %s (branch %s)\n", wtPath, branch)
	}
	// The working directory in the prompt follows --cwd on either host.
	briefRun := r
	briefRun.Cwd = cwd
	launch, err := launchArgv(harness, approvals, briefing(briefRun, role, slice), fl["model"])
	if err != nil {
		die("%v", err)
	}
	host := fl["host"]
	key, value := accountConfig(harness, fl["account"])
	if key != "" && key != "FRENS_ACCOUNT" && !filepath.IsAbs(value) {
		if host == "" {
			value = filepath.Join(home(), value)
		} else {
			// Rex --env passes literal strings. Resolve a named account on
			// the destination, keeping all user input in positional args.
			launch = append([]string{"sh", "-c", `setting="$1=$HOME/$2"; shift 2; exec env "$setting" "$@"`, "frens-account", key, value}, launch...)
			key = ""
		}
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
	if host == "" && (harness == "cc" || harness == "claude") {
		if key == "CLAUDE_CONFIG_DIR" {
			seedClaudeTrustAt(cwd, value)
		} else {
			seedClaudeTrust(cwd)
		}
	}
	anchor := r.ChannelBlock
	if r.LastBlock != "" {
		anchor = r.LastBlock
	}
	dir := splitDirFor(r.Splits)
	ratio := "50"
	if r.Splits == 0 {
		if host == "" && r.ChannelBlock == r.HubBlock {
			ratio = "68"
		} else {
			// Remote panes and older two-pane runs have no feed rail to reserve.
			dir = "right"
		}
	}
	if fl["ratio"] != "" {
		ratio = fl["ratio"]
	}
	if fl["split"] != "" {
		d, ok := forkDirs[strings.ToLower(fl["split"])]
		if !ok {
			die("unknown --split %q (left|right|up|down)", fl["split"])
		}
		dir = d
	}

	sa := []string{"split", "-b", anchor}
	if host != "" {
		// The destination server resolves its own default session and pane.
		sa = []string{"-S", host, "split"}
	}
	sa = append(sa, "--split="+dir, "--ratio", ratio, "-c", cwd,
		"--label", role,
		"--env", "FRENS_ME="+role,
		"--env", "FRENS_RUN="+r.Run,
		"--env", "FRENS_HUB_BLOCK="+r.HubBlock)
	if key != "" {
		sa = append(sa, "--env", key+"="+value)
	}
	sa = append(sa, "--json", "--")
	sa = append(sa, launch...)
	o := rexSplitJSON(sa...)
	block := firstBlock(o, "fren pane")
	if host == "" {
		r.LastBlock = block
		r.Splits++
		saveRun(r)
	}

	push(r, fmt.Sprintf("join %s %s %s", role, harness, block))
	fmt.Printf("added %s (%s, approvals=%s) in pane %s\n", role, harness, approvals, block)
}
