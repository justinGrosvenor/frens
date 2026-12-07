# frens

**Agent teams for [Rex](https://rex.computer).** Turn one agent session into a PM
that spawns a team of live, visible agent panes — each a real Claude Code or
Codex session you can click into and talk to — coordinating over a shared
channel toward one goal.

Unlike headless subagents, frens are *panes*: you see every teammate, you can
steer any of them directly, and they message each other over a channel that
rides Rex's own transport — so a teammate can be in the next pane or on another
box across your tailnet, with no difference in the code.

## Why

Subagents are private contractors: invisible, summarized back, gone. frens are a
team you can watch and direct. The launching session stays the PM — it
decomposes the goal, staffs the slices, and coordinates — it does not build.

## Install

```sh
./install.sh                # build + install to ~/.local/bin (atomic, re-signed)
# by hand (go 1.23+):  go build -o frens . && mv frens ~/.local/bin/
```

Install with `mv`, never `cp` over an existing `~/.local/bin/frens`: a running
`frens hub-drain` holds that file open, and overwriting it in place invalidates
the Mach-O signature cache on macOS, so every new `frens` dies with "Killed: 9".
`install.sh` does the atomic swap and ad-hoc re-sign for you.

Requires the [`rex`](https://rex.computer) CLI on PATH. No other dependencies —
pure Go stdlib.

## Use

```sh
# fork the current session into a new pane (direction = where it lands)
frens fork left|right|up|down [prompt]

# run a team
frens init "ship the import pipeline"            # opens a team tab (Channel + hub panes)
frens add parser  --harness cc    --brief "..."  # spawn a teammate pane, briefed on its slice
frens add writer  --harness codex --brief "..."
#   --harness cc|claude|codex|opencode|sh   --approvals auto (default) | manual
frens say parser  "the schema moved to v3"       # message a teammate (or: all | lead)
frens log                                        # the shared channel  (--tail N for the last N)
frens note schema v3                             # pin a fact for the team
frens recall schema                              # read one fact; omit the key for the whole board
handle=$(frens put sample.json)                  # store a payload (reads stdin without a file)
frens get "$handle" > copy.json                  # write the original bytes to stdout
frens roster                                     # who's who + their panes
frens done "parser handles v1-v3"                # a fren marks its slice complete
frens end                                        # close the team tab (keeps the log)
frens runs                                       # list runs (current marked *); frens rm <id> deletes one
```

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
     +--> fren: ...     any harness, any tailnet host

  every arrow is `rex send` into a pane; local and remote are the same path
```

- **The hub owns team coordination.** One drain process in the team tab writes
  the channel, roster, notes board, and inboxes. Teammates reach the hub over Rex.
- **The lead reads the channel.** The hub never types into the PM's terminal.
  Messages (including `frens say lead`) and completion reports appear in the
  Channel pane and in `frens log`, so the PM can keep typing uninterrupted.
- **Frens are block-id endpoints.** A fren *pushes*
  a framed line into the hub's intake pane with `rex send`; the hub folds it in
  and *delivers* by typing into each target pane. Rex routes `send` to any pane
  on any tailnet host, so local and remote are the same path. Delivery types the
  message, waits `FRENS_DELIVER_DELAY_MS` (default 150), then presses enter — the
  pause gives TUIs that debounce paste-style input time to settle, so the enter
  lands as submit rather than a dropped keystroke.
- **Harness-agnostic coms.** Typing into a pane is how any interactive agent
  takes its next turn, so the channel works for Claude Code, Codex, or anything
  else. Only *launching* a harness with an opening briefing is agent-specific —
  one `switch` in `add`.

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

Early. The coordination substrate (fork, init/add/say/done/log/roster/end/rm,
the hub drain, push delivery) works. Pushes into the hub are serialized with a
host-local lock, so concurrent frens don't corrupt the single-writer stream;
cross-host serialization waits on remote placement (a planned flag — the coms
are already host-agnostic). Message framing is base64 over the PTY: a frame over
~900 bytes is refused rather than silently truncated, until payload chunking
lands (planned) — but a fren's launch brief rides a file, not a frame, so briefs
have no length limit. A message addressed to a role that hasn't joined yet is
held and delivered when it joins, rather than dropped.
