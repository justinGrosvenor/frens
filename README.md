# frens

**Agent teams for [Rex](https://www.superlogical.com/rex).** Turn one agent session into a PM
that spawns a team of live, visible agent panes — each a real Claude Code or
Codex session you can click into and talk to — coordinating over a shared
channel toward one goal.

Unlike headless subagents, frens are *panes*: you see every teammate, you can
steer any of them directly, and they message each other over a channel that
rides Rex's own transport. Teammate panes can run locally or on a Rex host
across your tailnet.

## Why

Subagents are private contractors: invisible, summarized back, gone. frens are a
team you can watch and direct. The launching session stays the PM — it
decomposes the goal, staffs the slices, and coordinates — it does not build.

## Install

Use Go 1.23 or later. If the repository is private, authenticate Git to
GitHub and include `github.com/justinGrosvenor/frens` in `GOPRIVATE`.

```sh
go install github.com/justinGrosvenor/frens@latest
```

Add Go's binary directory to your PATH (`GOBIN`, or `$(go env GOPATH)/bin`
by default). The repository's `./install.sh` also fetches `@latest` and
installs it into `~/.local/bin`. Set `PREFIX` to choose another directory.
The script stages the binary, ad-hoc signs it on macOS, and atomically
replaces the executable so running hubs can finish using their original copy.

Requires the [`rex`](https://www.superlogical.com/rex) CLI on PATH. No other dependencies —
pure Go stdlib.

## Use

```sh
# fork the current session into a new pane (direction = where it lands)
frens fork left|right|up|down [prompt]

# run a team
frens init "ship the import pipeline"            # opens a team tab (Channel + hub panes)
frens add parser  --harness cc    --brief "..."  # spawn a teammate pane, briefed on its slice
frens add writer  --harness codex --brief "..."
frens add docs    --harness cc --model sonnet --account docs --host buildbox --brief "..."
frens add fixer   --harness cc --worktree --brief "..."  # own git branch + checkout, for its own PR
#   --harness cc|claude|codex|opencode|sh   --approvals auto (default) | manual
frens say parser  "the schema moved to v3"       # message a teammate (or: all | lead)
frens log                                        # the plain channel log
frens channel --tail 10                          # current roster + the last 10 channel lines
frens note schema v3                             # pin a fact for the team
frens recall schema                              # read one fact; omit the key for the whole board
handle=$(frens put sample.json)                  # store a payload (reads stdin without a file)
frens get "$handle" > copy.json                  # write the original bytes to stdout
frens roster                                     # who's who + their panes
frens done "parser handles v1-v3"                # a fren marks its slice complete
frens blocked "waiting on the schema decision"   # a fren raises its hand (roster -> blocked, pings the lead)
frens working                                    # clear a blocked status back to working
frens inbox                                      # PM: unread escalations / dones / blockers (default: lead)
frens wait --for done,lead,blocked               # PM: block until an event needs you (--timeout SEC)
frens gate schema-check --schema                 # a fren pauses at a checkpoint until the PM signs off
frens release gates schema-check                 # PM: clear a fren's gate so it proceeds
frens rebuild gates "redo from the parser up"    # PM: send a rebuild-from-here directive to a gated fren
frens cleanup --force                            # remove the run's fren worktrees + branches
frens end                                        # close the team tab (keeps the log + worktrees)
frens runs                                       # list runs (current marked *); frens rm <id> deletes one
```

### Worktree-per-fren

`frens add <role> --worktree` gives a fren its own git branch and checkout, so
several frens can work in parallel and each open its own PR without colliding in
one tree. The worktree lands under the frens-owned tree at
`~/.frens/worktrees/<run>-<role>` on branch `frens/<role>` (never your general
`~/worktrees`), branched off the run repo's current HEAD. It's local to this
host, so it can't be combined with `--host`.

Teardown is guaranteed, never a silent orphan:

- `frens end` keeps the worktrees and branches (for review/merge) but prints each
  one and the command to remove it.
- `frens cleanup [--force]` removes the run's worktrees; `--force` also discards
  uncommitted changes and deletes the branches. Without `--force`, a dirty
  worktree is kept and reported rather than destroyed.
- `frens rm <run>` force-removes every worktree and branch before deleting the
  run.

`--approvals auto` (the default) launches each fren with no permission prompts,
so the team runs unattended; `--approvals manual` keeps the harness's normal
in-pane approvals. Under `auto`, Claude Code frens get
`--dangerously-skip-permissions` and Codex frens run `--sandbox
danger-full-access` — Codex's lighter `workspace-write` sandbox walls the fren
off from the Rex socket, so a sandboxed Codex fren can't reach the coms at all.

Codex frens also launch with `-c shell_environment_policy.inherit=all` (both
modes). Codex's default policy does not pass the parent env into the shell
commands the model runs, so without it a Codex fren's `FRENS_ME` never reaches
`frens say` and the fren reports itself as `lead`. (This is Codex-specific —
Claude Code runs shell tools with the inherited env already.)

Before spawning a Claude Code fren, `add` pre-accepts its cwd's folder-trust
gate in `~/.claude.json` (`.projects["<abs cwd>"].hasTrustDialogAccepted`), so
the fren doesn't stall on the "trust this folder?" dialog that
`--dangerously-skip-permissions` does not reliably clear. It's best effort: a
missing or unreadable config is left untouched, and only that one key changes.

Teammates get `FRENS_ME` / `FRENS_RUN` / `FRENS_HUB_BLOCK` in their env, so
inside a fren `frens say`/`log`/`done` need no flags. A fren's own name resolves
`FRENS_ME` first, then `$REX_BLOCK` matched against the roster (the pane it is
running in), then falls back to `lead` — so a fren that lost its env still routes
the way its pane does.

### The attention loop

The hub never types into the PM's own pane (a delivery there would clobber what
the PM is typing), so the PM reads the channel rather than being interrupted.
Three commands keep that from meaning "poll and hope":

- A fren that gets stuck runs `frens blocked "<why>"` — the hub sets its roster
  status to `blocked` (the roster colours it) and records the reason in the
  lead's inbox. `frens working` clears it again.
- `frens inbox` prints the caller's unread events — for the PM (the default
  reader, `lead`) that's every `frens say lead`, every `done`, and every
  `blocked`, each shown once: a per-reader cursor advances on read, so the next
  call shows only what's new. `--who <role>` reads another role's inbox, `--peek`
  shows without advancing.
- `frens wait --for done,lead,blocked [--timeout SEC]` blocks until a matching
  event lands on the channel, then prints it and exits (exit 3 on timeout) — the
  PM's poll loop as a single awaitable call. `--for any` matches any new line.

### PM gates

A gate is the raise-hand taken one step further: where `blocked` means "I'm
stuck", a gate means "I'm deliberately parked at this checkpoint and I will not
move until you clear me." It's how a fren pauses for PM sign-off — a schema
review, a rebuild decision, any "stop and look before I go on" point.

- `frens gate <name> [--schema|--rebuild] [--timeout SEC]` — the calling fren
  pauses. It sets its roster status to `gated:<name>` (through the same hub status
  path as `blocked`), pings the lead's inbox, and then **blocks** — polling its
  gate record the way `frens wait` polls the channel — until the PM releases it
  (or the timeout fires, exit 3). `--schema` / `--rebuild` tag the checkpoint as a
  hint the PM sees in the ping.
- `frens release <role> [name]` — the PM clears that fren's gate so it proceeds.
  The optional `name` guards against releasing the wrong checkpoint.
- `frens rebuild <role> <directive...>` — the PM clears the gate **and** hands the
  fren a rebuild-from-here directive, delivered to its pane and recorded on the
  channel; the fren's blocking `gate` call prints the directive as it resumes.

The gate ping is phrased so the PM catches it today with the existing matchers —
`frens wait --for blocked` (and `--for lead`) both fire on a gate — and it shows
up in `frens inbox` like any other escalation. The gate record itself is a small
per-role file in the run dir (`~/.frens/<run>/gates/<role>.gate`); like the
payload spool it's written directly by the client, never through the hub, since
the fren creates it and only the PM mutates it afterwards.

## Worked example

Harden the tool with a team of its own. From any Rex pane:

```sh
# 1. the PM opens a team tab: a Channel pane + the hub drain pane
frens init "harden frens: tests + README" --cwd ~/src/frens

# 2. staff two slices sliced so they never touch the same file
frens add tests --harness codex  --brief "write main_test.go for the pure helpers; run go test; frens done when green"
frens add docs  --harness claude --brief "add a Worked example + architecture diagram to README.md only"

# 3. coordinate over the shared channel
frens say all "tests owns main_test.go, docs owns README.md, stay off each others files"
frens log       # watch progress land
frens roster    # who is on the team, and the pane each one is in

# 4. after the tests fren runs `frens done "go test ./... passed"`, the PM sees
#    [done:tests] go test ./... passed
frens log --tail 5

# 5. close the tab once the work is integrated (the channel log is kept)
frens end
```

Every `add` opens a real agent pane you can click into and talk to directly: it
answers you and still reports to the channel, so the user and the PM both follow
along.

## How it works

```
  lead (PM)
     |  frens say  ->  rex send  ->  hub intake pane
     v
  hub drain   (the one writer of channel.log / roster.json / notes.json / inbox/*)
     |  deliver    ->  rex send  ->  each target pane's next turn
     +--> fren: tests  (codex)
     +--> fren: docs   (claude)
     +--> fren: ...     other teammate panes
```

- **The hub owns team coordination.** One drain process in the team tab writes
  the channel, roster, notes board, and inboxes. Teammates reach the hub over Rex.
- **The lead reads the channel.** The hub never types into the PM's terminal.
  Messages (including `frens say lead`) and completion reports appear in the
  Channel pane and in `frens log`, so the PM can keep typing uninterrupted.
- **Transport frames.** A sender pushes a line into the hub with `rex send`.
  A line of up to 900 bytes fits in one frame. For a longer line, the sender
  holds the run's push lock across the whole sequence and sends
  `chunk <msgid> <seq> <total> <b64>` frames. Each carries part of the original
  line. The drain groups frames by message ID, orders them by sequence number
  (starting at zero), and processes the complete line once all parts arrive.
  The drain buffers up to 64 incomplete messages and 1 MiB of decoded frame
  data in total. If either limit is exceeded, it drops the oldest incomplete
  message and records the drop in the channel.
- **Delivery.** The hub targets a teammate by its Rex block ID. It types the
  message, waits `FRENS_DELIVER_DELAY_MS` (default 150), then presses enter — the
  pause gives TUIs that debounce paste-style input time to settle, so the enter
  lands as submit rather than a dropped keystroke.
- **Launch dimensions.** `add` builds the harness argv and environment before
  asking Rex to open the pane. For Claude Code and Codex, `--model ID` passes
  `--model ID` before the opening prompt. OpenCode and shell panes ignore it.
  `--account ID` selects a profile directory on the destination host. Sign in
  there beforehand using the harness's normal login.

  | Harness | Directory selected by `--account ID` | Environment variable |
  | --- | --- | --- |
  | Claude Code | `~/.claude-ID` | `CLAUDE_CONFIG_DIR` |
  | Codex | `~/.codex-ID` | `CODEX_HOME` |
  | OpenCode | `~/.local/share/opencode-ID` | `XDG_DATA_HOME` |

  An absolute directory path also works. An API key in the destination
  environment can take precedence over a saved login. Shell panes receive the
  account selector as `FRENS_ACCOUNT`.
- **Remote placement.** `--host HOST` runs `rex -S HOST split` in the
  destination’s default session. Rex needs one unambiguous destination session,
  along with frens, the harness, and the working directory
  (`--cwd` overrides the team's directory). The remote pane receives the brief
  in its argv. The hub uses its local copy to populate the roster.
- **Channel view.** `frens channel` reads `roster.json` for each role's
  harness and status, then formats `channel.log` with a consistent colour per
  role. `--tail N` limits the log lines and keeps the roster visible. The
  Channel pane opened by `init` follows the live log.

## Shared memory

- **Channel** — Use `frens say` for short questions and updates. Teammates get
  them in their panes and can catch up with `frens log`.
- **Notes board** — Use `frens note <key> <value>` for a fact the team should
  carry forward. Current notes appear in each new fren's briefing.
  `frens recall [key]` reads one fact or lists the board.
- **Payload spool** — Use `frens put [file]` for larger context. It prints a
  `mem:` handle derived from the content, so identical bytes get the same handle.
  Send the handle over the channel. A teammate in the same run on the same host
  can read the bytes with `frens get mem:<id>`.

## Status

Long messages, notes, and completion summaries can span multiple PTY frames.
Senders on the same host share a per-run push lock. A message addressed to a
role that hasn't joined yet is held until it joins. Launch briefs still travel
in the harness argv, with a copy in the run directory for the hub's roster.

`frens add` accepts `--model`, `--account`, and `--host`. `frens channel` shows
the roster and a colour-coded snapshot of the channel. Set `NO_COLOR=1` for a
plain view, or use `frens log` for the original channel text.

Remote placement currently covers the launch. Hub delivery between independent
Rex servers is a follow-up. If sending text to a pane fails, the hub skips
Enter for that pane. A failed text send or Enter produces a channel entry
`(delivery to <block> failed: ...)`. The hub continues with the remaining
recipients and subsequent messages.
Remote teammates need access to the run directory (`~/.frens/<run-id>`) for
commands that read team state. Prepare any Claude Code folder trust on the
destination.
`frens end` closes the local team tab. Close remote panes on their Rex host
when the team is finished.
