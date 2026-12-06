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
go build -o frens .        # go 1.23+; the same toolchain Rex ships with
cp frens ~/.local/bin/      # anywhere on PATH
```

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
frens say parser  "the schema moved to v3"       # message a teammate (or: all | lead)
frens log                                        # the shared channel
frens roster                                     # who's who + their panes
frens done "parser handles v1-v3"                # a fren marks its slice complete
frens end                                        # close the team tab (keeps the log)
```

Teammates get `FRENS_ME` / `FRENS_RUN` / `FRENS_HUB_BLOCK` in their env, so
inside a fren `frens say`/`log`/`done` need no flags.

## How it works

- **The hub owns all state.** One single-writer drain process (a pane in the
  team tab) is the only writer of the channel, roster, and inboxes. No shared
  filesystem across machines, no locks, no replication.
- **Frens are block-id endpoints.** A fren never writes shared state. It *pushes*
  a framed line into the hub's intake pane with `rex send`; the hub folds it in
  and *delivers* by typing into each target pane. Rex routes `send` to any pane
  on any tailnet host, so local and remote are the same path.
- **Harness-agnostic coms.** Typing into a pane is how any interactive agent
  takes its next turn, so the channel works for Claude Code, Codex, or anything
  else. Only *launching* a harness with an opening briefing is agent-specific —
  one `switch` in `add`.

## Status

Early. The coordination substrate (fork, init/add/say/done/log/roster/end, the
hub drain, push delivery) works. Remote placement is a planned flag (the coms
are already host-agnostic). Message framing is base64 over the PTY; very long
messages should be chunked (planned).
