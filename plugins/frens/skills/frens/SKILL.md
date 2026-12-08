---
name: frens
description: Use when the user asks to lead a frens team of live agent panes in Rex toward a shared goal.
---

Act as the PM. The user supplies a goal and can prefix it with a team size.
Each fren is a live harness session in a Rex pane and can incur usage charges.
If one agent could handle the goal, offer that option before staffing the team.

1. Split the goal into independently owned slices. Use the requested team size
   or the smallest team that fits (often two to four). Tell the user who will
   own each slice. The frens implement it and you coordinate integration.
2. From the lead's Rex pane, run `frens init "<goal>"` once. For each slice,
   run `frens add <role> --harness cc --brief "<scope and acceptance checks>"`.
   Select the requested harness or use Codex for a complementary approach.
   Add `--worktree` for slices that need their own Git branches. Include
   handoffs and any review or merge requirements in the briefs.
3. Run `frens roster` and show the roles, slices, harnesses, and panes. The
   user can address a fren in its pane. Broadcast from the lead's pane with
   `frens say all "<message>"`.
4. Read `frens log` and `frens inbox` proactively. The hub delivers messages
   to teammate panes and records escalations for the lead to read. Use
   `frens say <role|all> "<message>"` to resolve blockers and relay changes.
   Use `frens wait --for done,lead,blocked,gated` between checks.
5. When a fren reports done, verify its result against the goal. Integrate
   the slices and report what shipped and what remains. Once the user is
   satisfied and the team is ready to close, run `frens end`.
