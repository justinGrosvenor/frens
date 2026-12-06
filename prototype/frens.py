#!/usr/bin/env python3
"""frens — launch and coordinate a team of live agent panes in Rex.

The launching session is the LEAD: it decomposes a goal, spawns teammates (each
a real, user-visible agent pane), and coordinates over a shared channel. Unlike
headless subagents, every fren is a pane the user can click into and talk to.

The coms channel is harness-agnostic: a message is appended to a shared
channel.log (shown live in the Channel pane) and typed straight into the target
teammate's pane with `rex send`, which any interactive agent takes as its next
turn. Only *launching* an agent with an opening briefing is harness-specific —
that lives in HARNESSES below, so adding gemini/aider/opencode is one line.

Verbs:
  frens init "<goal>" [--cwd DIR] [--name NAME]
        Start a run: makes ~/.frens/<run>/, opens a team tab with a Channel
        pane, registers the lead pane ($REX_BLOCK). Prints the run id.
  frens add <role> [--harness cc|codex|sh] [--brief TEXT|--brief-file F]
           [--cwd DIR] [--split below|right|left|above] [--ratio N] [--run ID]
        Spawn a teammate agent pane, briefed with the goal + its slice + the
        coms protocol. Records it in the roster.
  frens say <role|all|lead> "<msg>" [--from WHO] [--run ID]
        Post to the channel and nudge the target pane(s).
  frens log [--tail N] [--run ID]        Show channel history.
  frens roster [--run ID]                Show goal + who's who + panes.
  frens done "<summary>" [--run ID]      Mark your slice done + announce it.
  frens end [--run ID]                   Close the team tab (keeps the log).
  frens runs                             List known runs.

Identity: spawned panes get FRENS_ME=<role> and FRENS_RUN=<id> in their env, so
`frens say`/`frens done` need no flags. The lead defaults to ~/.frens/current.
"""
from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import re
import subprocess
import sys
import uuid
from pathlib import Path

ROOT = Path.home() / ".frens"
CURRENT = ROOT / "current"

# Harness registry: name -> how to launch it in a pane with an opening briefing.
# `cmd(brief)` returns the argv after the login shell. The coms layer is the
# same for every harness; only this differs.
HARNESSES = {
    "cc":     lambda brief: ["claude", brief] if brief else ["claude"],
    "claude": lambda brief: ["claude", brief] if brief else ["claude"],
    "codex":  lambda brief: ["codex", brief] if brief else ["codex"],
    # A plain shell teammate — a utility pane, and what the plumbing tests use.
    "sh":     lambda brief: ["bash"],
    # Future (one line each once verified):
    # "gemini": lambda brief: ["gemini", "-i", brief] if brief else ["gemini"],
    # "aider":  lambda brief: ["aider", "--message", brief] if brief else ["aider"],
}


def die(msg: str, code: int = 1):
    print(f"frens: {msg}", file=sys.stderr)
    sys.exit(code)


def rex(*args: str) -> str:
    r = subprocess.run(["rex", *args], capture_output=True, text=True)
    if r.returncode != 0:
        die(f"`rex {' '.join(args)}` failed: {r.stderr.strip() or r.stdout.strip()}")
    return r.stdout


def rex_json(*args: str):
    return json.loads(rex(*args))


# ---- run state -------------------------------------------------------------

def run_dir(run_id: str) -> Path:
    return ROOT / run_id


def load_run(run_id: str | None) -> dict:
    if not run_id:
        run_id = os.environ.get("FRENS_RUN")
    if not run_id and CURRENT.exists():
        run_id = CURRENT.read_text().strip()
    if not run_id:
        die("no run specified and no current run (run `frens init` first, or pass --run)")
    f = run_dir(run_id) / "run.json"
    if not f.exists():
        die(f"unknown run {run_id!r}")
    data = json.loads(f.read_text())
    data["_dir"] = str(run_dir(run_id))
    return data


def save_run(data: dict):
    d = Path(data["_dir"])
    out = {k: v for k, v in data.items() if not k.startswith("_")}
    (d / "run.json").write_text(json.dumps(out, indent=2))


def channel_path(data: dict) -> Path:
    return Path(data["_dir"]) / "channel.log"


def append_channel(data: dict, frm: str, to: str, msg: str):
    ts = dt.datetime.now().strftime("%H:%M:%S")
    line = f"[{ts}] {frm} → {to}: {msg}"
    with channel_path(data).open("a") as fh:
        fh.write(line + "\n")


def oneline(msg: str) -> str:
    return re.sub(r"\s*\n\s*", " ⏎ ", msg).strip()


def nudge(block: str, text: str):
    rex("send", "-b", block, text)
    rex("send-key", "-b", block, "enter")


# ---- verbs -----------------------------------------------------------------

def cmd_init(a):
    ROOT.mkdir(exist_ok=True)
    run_id = dt.datetime.now().strftime("%m%d-%H%M") + "-" + uuid.uuid4().hex[:4]
    d = run_dir(run_id)
    d.mkdir(parents=True)
    (d / "channel.log").touch()
    cwd = a.cwd or os.getcwd()
    name = a.name or ("frens: " + (a.goal[:28]))

    win = rex_json(
        "window", "new", name, "-c", cwd, "--json",
        "--", "tail", "-n", "+1", "-F", str(d / "channel.log"),
    )
    channel_block = (win.get("block_ids") or [None])[0]
    window_id = win.get("window_id")

    data = {
        "_dir": str(d),
        "run": run_id,
        "goal": a.goal,
        "cwd": cwd,
        "window": window_id,
        "channel_block": channel_block,
        "lead_block": os.environ.get("REX_BLOCK"),
        "roster": [],
    }
    save_run(data)
    CURRENT.write_text(run_id)
    append_channel(data, "lead", "all", f"team opened. goal: {a.goal}")
    print(f"run:     {run_id}")
    print(f"goal:    {a.goal}")
    print(f"tab:     {window_id} (Channel pane {channel_block})")
    print(f"lead:    {data['lead_block']}")
    print("next: `frens add <role> --harness cc --brief \"<slice>\"` for each teammate")


def _anchor_and_split(data, split_opt):
    roster = data["roster"]
    if not roster:
        return data["channel_block"], (split_opt or "below")
    return roster[-1]["block"], (split_opt or "right")


def _briefing(data, role, harness, brief):
    goal = data["goal"]
    return (
        f'You are "{role}", one agent on a "frens" team led by another agent. '
        f'Shared goal: {goal}\n\n'
        f'YOUR SLICE: {brief}\n\n'
        f'Coms (harness-agnostic CLI, already on PATH; you are FRENS_ME={role}, '
        f'FRENS_RUN={data["run"]} — no flags needed):\n'
        f'  frens log               # read the shared channel; do this first\n'
        f'  frens roster            # see teammates + the lead\n'
        f'  frens say <role|all|lead> "msg"   # message a teammate / everyone / the lead\n'
        f'  frens done "summary"    # when your slice is complete\n\n'
        f'Messages from teammates arrive in your input prefixed "[frens X → you]". '
        f'Work only your slice; coordinate boundaries over the channel; post progress '
        f'and blockers to the channel so the lead and the user can follow. '
        f'Start now by running `frens log` and `frens roster`, then begin.'
    )


def cmd_add(a):
    data = load_run(a.run)
    if a.role in [m["role"] for m in data["roster"]]:
        die(f"role {a.role!r} already on the team")
    if a.harness not in HARNESSES:
        die(f"unknown harness {a.harness!r} (have: {', '.join(sorted(HARNESSES))})")
    brief = a.brief
    if a.brief_file:
        brief = Path(a.brief_file).read_text().strip()
    brief = brief or "(no slice specified; coordinate with the lead over the channel)"

    cwd = a.cwd or data["cwd"]
    anchor, split = _anchor_and_split(data, a.split)
    full_brief = _briefing(data, a.role, a.harness, brief) if a.harness != "sh" else ""
    argv = HARNESSES[a.harness](full_brief)

    created = rex_json(
        "split", "-b", anchor, f"--split={split}", "--ratio", str(a.ratio),
        "-c", cwd, "--label", a.role,
        "--env", f"FRENS_ME={a.role}", "--env", f"FRENS_RUN={data['run']}",
        "--json", "--", *argv,
    )
    block = (created.get("block_ids") or [None])[0]
    data["roster"].append({
        "role": a.role, "harness": a.harness, "block": block,
        "cwd": cwd, "status": "working", "slice": brief,
    })
    save_run(data)
    append_channel(data, "lead", "all", f"{a.role} joined ({a.harness}) — {oneline(brief)[:120]}")
    print(f"added {a.role} ({a.harness}) in pane {block}")


def _targets(data, to, exclude=None):
    roster = data["roster"]
    if to == "all":
        return [(m["role"], m["block"]) for m in roster if m["role"] != exclude]
    if to == "lead":
        return [("lead", data.get("lead_block"))] if data.get("lead_block") else []
    for m in roster:
        if m["role"] == to:
            return [(to, m["block"])]
    return []


def cmd_say(a):
    data = load_run(a.run)
    frm = a.frm or os.environ.get("FRENS_ME") or "lead"
    msg = a.msg
    append_channel(data, frm, a.to, msg)
    tgts = _targets(data, a.to, exclude=frm)
    if a.to not in ("all", "lead") and not tgts:
        die(f"no teammate named {a.to!r} (see `frens roster`)")
    delivered = []
    for role, block in tgts:
        if not block:
            continue
        nudge(block, f"[frens {frm} → you] {oneline(msg)}")
        delivered.append(role)
    where = ", ".join(delivered) if delivered else "channel only"
    print(f"{frm} → {a.to}: delivered to {where}")


def cmd_log(a):
    data = load_run(a.run)
    lines = channel_path(data).read_text().splitlines()
    if a.tail:
        lines = lines[-a.tail:]
    print("\n".join(lines) if lines else "(channel empty)")


def cmd_roster(a):
    data = load_run(a.run)
    print(f"run:  {data['run']}")
    print(f"goal: {data['goal']}")
    print(f"tab:  {data['window']}   channel: {data['channel_block']}   lead: {data.get('lead_block')}")
    if not data["roster"]:
        print("(no teammates yet)")
        return
    for m in data["roster"]:
        print(f"  {m['role']:12} {m['harness']:6} {m['status']:8} {m['block']}")
        print(f"               slice: {oneline(m['slice'])[:100]}")


def cmd_done(a):
    data = load_run(a.run)
    me = os.environ.get("FRENS_ME") or "lead"
    for m in data["roster"]:
        if m["role"] == me:
            m["status"] = "done"
    save_run(data)
    append_channel(data, me, "all", f"[done] {a.summary}")
    for role, block in _targets(data, "all", exclude=me):
        if block:
            nudge(block, f"[frens {me} → you] [done] {oneline(a.summary)}")
    if data.get("lead_block"):
        nudge(data["lead_block"], f"[frens {me} → you] [done] {oneline(a.summary)}")
    print(f"{me} marked done")


def cmd_end(a):
    data = load_run(a.run)
    if data.get("window"):
        rex("window", "close", data["window"])
    if CURRENT.exists() and CURRENT.read_text().strip() == data["run"]:
        CURRENT.unlink()
    print(f"closed team tab for run {data['run']} (log kept at {data['_dir']}/channel.log)")


def cmd_runs(a):
    if not ROOT.is_dir():
        print("(no runs)")
        return
    cur = CURRENT.read_text().strip() if CURRENT.exists() else None
    for p in sorted(ROOT.glob("*/run.json")):
        d = json.loads(p.read_text())
        mark = "*" if d.get("run") == cur else " "
        print(f"{mark} {d.get('run')}  {d.get('goal','')[:50]}  ({len(d.get('roster',[]))} frens)")


def build_parser():
    p = argparse.ArgumentParser(prog="frens", description=__doc__,
                                formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)

    s = sub.add_parser("init"); s.add_argument("goal"); s.add_argument("--cwd"); s.add_argument("--name"); s.set_defaults(fn=cmd_init)
    s = sub.add_parser("add"); s.add_argument("role"); s.add_argument("--harness", default="cc")
    s.add_argument("--brief", default=""); s.add_argument("--brief-file", dest="brief_file")
    s.add_argument("--cwd"); s.add_argument("--split"); s.add_argument("--ratio", type=int, default=50)
    s.add_argument("--run"); s.set_defaults(fn=cmd_add)
    s = sub.add_parser("say"); s.add_argument("to"); s.add_argument("msg")
    s.add_argument("--from", dest="frm"); s.add_argument("--run"); s.set_defaults(fn=cmd_say)
    s = sub.add_parser("log"); s.add_argument("--tail", type=int); s.add_argument("--run"); s.set_defaults(fn=cmd_log)
    s = sub.add_parser("roster"); s.add_argument("--run"); s.set_defaults(fn=cmd_roster)
    s = sub.add_parser("done"); s.add_argument("summary"); s.add_argument("--run"); s.set_defaults(fn=cmd_done)
    s = sub.add_parser("end"); s.add_argument("--run"); s.set_defaults(fn=cmd_end)
    s = sub.add_parser("runs"); s.set_defaults(fn=cmd_runs)
    return p


if __name__ == "__main__":
    args = build_parser().parse_args()
    args.fn(args)
