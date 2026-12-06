#!/usr/bin/env python3
"""rex-fork — fork the AI-agent session running in a neighboring Rex pane.

Usage:
    rex-fork <left|right|up|down|l|r|u|d> [prompt...]

Looks at the Rex pane in the given direction relative to the current pane
($REX_BLOCK), figures out whether it is running Claude Code or Codex, recovers
the exact session it is on, and opens a *fork* of that session in a fresh pane
split beside it. Works whether the caller is Claude Code or Codex — it reasons
about the neighbor, not about itself.

Session resolution (most precise first):
  1. the id on the live process's own command line
     (`claude --resume/-r/--session-id <id>`, `codex resume|fork <id>`)
  2. the newest transcript in the neighbor's working directory
     (claude: ~/.claude/projects/<slug>/*.jsonl ;  codex: `fork --last`)

Env knobs:
  REX_FORK_SPLIT   where the fork lands relative to the neighbor
                   (right|left|above|below, default: right)
  REX_FORK_RATIO   split ratio 1-99 for the new pane (default: 50)
  REX_FORK_BLOCK   override the reference pane (defaults to $REX_BLOCK)
"""
from __future__ import annotations

import json
import os
import re
import subprocess
import sys
from pathlib import Path

UUID_RE = re.compile(
    r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}"
)
DIR_ALIASES = {"l": "left", "r": "right", "u": "up", "d": "down"}
PLACEMENT = os.environ.get("REX_FORK_SPLIT", "right")
RATIO = os.environ.get("REX_FORK_RATIO", "50")


def die(msg: str, code: int = 1):
    print(f"rex-fork: {msg}", file=sys.stderr)
    sys.exit(code)


def rex(*args: str) -> str:
    r = subprocess.run(["rex", *args], capture_output=True, text=True)
    if r.returncode != 0:
        die(f"`rex {' '.join(args)}` failed: {r.stderr.strip() or r.stdout.strip()}")
    return r.stdout


def rex_json(*args: str):
    return json.loads(rex(*args))


# ---- layout geometry -------------------------------------------------------

def _leaves(node, out):
    if "block_id" in node:
        out.append((node["block_id"], node["rect"]))  # rect = [x, y, w, h]
    if "split" in node:
        _leaves(node["split"]["before"], out)
        _leaves(node["split"]["after"], out)


def window_leaves(me: str):
    data = rex_json("session", "inspect", "--json")
    for w in data["windows"]:
        acc = []
        for layer in w.get("layers", []):
            lay = layer.get("layout")
            if lay:
                _leaves(lay, acc)
        if any(b == me for b, _ in acc):
            return acc
    die(f"current pane {me} is not in any window layout (is $REX_BLOCK current?)")


def neighbor(me: str, direction: str):
    leaves = window_leaves(me)
    rects = dict(leaves)
    if me not in rects:
        die("could not locate the current pane in its window")
    mx, my, mw, mh = rects[me]

    def ov(a0, a1, b0, b1):
        return max(0.0, min(a1, b1) - max(a0, b0))

    best, best_d = None, float("inf")
    for b, (x, y, w, h) in leaves:
        if b == me:
            continue
        if direction == "left" and x + w <= mx + 1e-6 and ov(my, my + mh, y, y + h) > 1e-6:
            d = mx - (x + w)
        elif direction == "right" and x >= mx + mw - 1e-6 and ov(my, my + mh, y, y + h) > 1e-6:
            d = x - (mx + mw)
        elif direction == "up" and y + h <= my + 1e-6 and ov(mx, mx + mw, x, x + w) > 1e-6:
            d = my - (y + h)
        elif direction == "down" and y >= my + mh - 1e-6 and ov(mx, mx + mw, x, x + w) > 1e-6:
            d = y - (my + mh)
        else:
            continue
        if d < best_d:
            best_d, best = d, b
    return best


# ---- neighbor process introspection ---------------------------------------

def foreground(block: str):
    p = rex_json("block", "call", "-b", block, "process")
    return p.get("foreground") or {}


def full_argv(pid: int) -> str:
    r = subprocess.run(["ps", "-o", "command=", "-p", str(pid)], capture_output=True, text=True)
    return r.stdout.strip()


def cwd_slug(cwd: str) -> str:
    # Claude Code stores transcripts under ~/.claude/projects/<slug>/ where the
    # slug is the absolute cwd with every "/" and "." turned into "-".
    return re.sub(r"[/.]", "-", cwd)


def newest_claude_session(cwd: str):
    d = Path.home() / ".claude" / "projects" / cwd_slug(cwd)
    files = sorted(d.glob("*.jsonl"), key=lambda p: p.stat().st_mtime, reverse=True) if d.is_dir() else []
    return files[0].stem if files else None


def resolve(fg: dict):
    """Return (agent, cwd, fork_argv_list, how) or None if the pane isn't a forkable agent."""
    name = (fg.get("argv0") or "").lower()
    invoked = os.path.basename(fg.get("invoked_path") or "").lower()
    cwd = fg.get("cwd") or os.getcwd()
    pid = fg.get("pid")
    argv = full_argv(pid) if pid else ""

    is_claude = name == "claude" or invoked == "claude"
    is_codex = name == "codex" or invoked == "codex"

    if is_claude:
        sid = None
        m = re.search(r"(?:--resume|--session-id|-r)\s+(" + UUID_RE.pattern + ")", argv)
        if m:
            sid, how = m.group(1), "from command line"
        else:
            sid = newest_claude_session(cwd)
            how = "newest transcript in cwd" if sid else None
        if not sid:
            die(f"neighbor is Claude Code but no session was found under {cwd}")
        return ("claude", cwd, ["claude", "--resume", sid, "--fork-session"], f"{sid} ({how})")

    if is_codex:
        m = re.search(r"\b(?:resume|fork)\b\s+(" + UUID_RE.pattern + ")", argv)
        if m:
            sid = m.group(1)
            return ("codex", cwd, ["codex", "fork", sid], f"{sid} (from command line)")
        return ("codex", cwd, ["codex", "fork", "--last"], "most recent in cwd (--last)")

    return None


# ---- main ------------------------------------------------------------------

def main(argv):
    if not argv or argv[0] in ("-h", "--help"):
        print(__doc__)
        sys.exit(0 if argv else 2)

    dry = False
    if argv and argv[0] in ("-n", "--dry-run"):
        dry = True
        argv = argv[1:]
    dry = dry or os.environ.get("REX_FORK_DRYRUN") == "1"
    if not argv:
        die("missing direction (left/right/up/down)", 2)

    direction = DIR_ALIASES.get(argv[0].lower(), argv[0].lower())
    if direction not in ("left", "right", "up", "down"):
        die(f"unknown direction {argv[0]!r} (use left/right/up/down)", 2)
    prompt = argv[1:]

    me = os.environ.get("REX_FORK_BLOCK") or os.environ.get("REX_BLOCK")
    if not me:
        die("$REX_BLOCK is not set — run this inside a Rex pane")

    nb = neighbor(me, direction)
    if not nb:
        die(f"no pane to the {direction} of the current one")

    fg = foreground(nb)
    resolved = resolve(fg)
    if not resolved:
        argv0 = fg.get("argv0") or "nothing"
        die(f"the {direction} pane is running {argv0!r}, not Claude Code or Codex")

    agent, cwd, cmd, how = resolved
    cmd = cmd + list(prompt)

    if dry:
        print(f"[dry-run] would fork the {direction} pane ({nb}): {agent} session {how}")
        print(f"[dry-run]   cwd: {cwd}")
        print(f"[dry-run]   cmd: {' '.join(cmd)}")
        print(f"[dry-run]   lands: split {PLACEMENT} (ratio {RATIO}) of {nb}")
        return

    created = rex_json(
        "split", "-b", nb, f"--split={PLACEMENT}", "--ratio", str(RATIO),
        "-c", cwd, "--json", "--", *cmd,
    )
    new_block = (created.get("block_ids") or ["?"])[0]
    pretty = " ".join(cmd)
    print(f"Forked the {direction} pane's {agent} session {how}.")
    print(f"  cwd:   {cwd}")
    print(f"  ran:   {pretty}")
    print(f"  pane:  {new_block} (split {PLACEMENT} of {nb})")


if __name__ == "__main__":
    main(sys.argv[1:])
