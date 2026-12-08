# frens

**A PM for a team of agent panes, built for [Rex](https://www.superlogical.com/rex).** Your current agent session
becomes the project manager (PM). It gives each teammate, or *fren*, a slice of
the job and opens a pane where you can watch the work, read the conversation,
or talk to the agent yourself.

Use it when several agents can work in parallel but someone still needs to
answer questions, review changes, and decide what lands. For a quick
investigation, two frens can read the same checkout and report what they find.
For unattended code changes, give each writer a branch and worktree, assign a
reviewer, and have the PM merge each pull request after CI passes.

## Install from a checkout

You'll need access to this repository, Git, and Go 1.23 or later. To run a team,
open a Rex session with the `rex` CLI and your chosen agent CLI on PATH. Sign in
to the agent harness before using it.

```sh
git clone https://github.com/justinGrosvenor/frens.git
cd frens
./install.sh
export PATH="$HOME/.local/bin:$PATH"
frens --version
```

The installer builds the checkout and replaces `~/.local/bin/frens` atomically.
An existing hub can finish using its running binary. Set `PREFIX` to choose
another bin directory.

## Run a first team

To have Claude Code staff the team for you, install the PM skill from the frens
checkout. In a new Claude Code session in Rex, enter
`/frens:frens 2 Find one gap in our getting-started instructions. Report findings only.`
The playbook asks the PM to split the work and coordinate the frens.
[Local plugin setup](plugins/frens/README.md) · [PM playbook](plugins/frens/skills/frens/SKILL.md)

To run that team directly, open the project you want to inspect in a Rex
agent pane. Run these commands from that pane, which will be the PM. Both
frens use Claude Code (`cc`) and keep its normal command approval prompts.

```sh
frens init "Find one gap in our getting-started instructions"
frens add reader --harness cc --approvals manual \
  --brief "Read only. Report the first unclear README step with frens done."
frens add checker --harness cc --approvals manual \
  --brief "Read only. Check setup steps against source. Report with frens done."
frens roster
```

Rex opens a team tab with a channel, a hub, and the two teammate panes. The PM
stays in its original pane. `frens inbox` shows replies and completion reports.
Once both roles show `done` in the roster, the PM can summarize their findings
and run `frens end` to close the tab and keep the log.

`frens add` also supports Codex, OpenCode, and a shell. The default approval
mode is `auto` for unattended work. In this mode Claude Code skips permission
prompts and Codex runs with full filesystem access and approvals disabled.
Use `--approvals manual` to keep the harness's own approval behavior.

## Shipping changes through review

For a governed run, use a repository with a protected target branch and
required CI checks. Give the team Git access and an authenticated PR tool such
as the GitHub CLI. GitHub enforces the repository rules. The PM and reviewer
carry out the following workflow.

1. **Assign one change per PR.** Start the run from an up-to-date checkout.
   Use `frens add parser --worktree --brief "Implement the parser change and open a PR"`
   for a writer. Each local writer gets its own checkout and branch based on
   the current HEAD. A reviewer who only reads PRs can share the PM's checkout.
2. **Make the handoff explicit.** The writer implements its slice, rebases on
   the target branch, runs local checks, and opens a PR. It sends the number to
   the reviewer with a message such as `frens say reviewer "PR #42 is ready"`.
3. **Review the diff.** The reviewer records a verdict on the PR and tells the
   PM. The writer addresses findings and asks for another review. If everyone
   shares a GitHub identity, the reviewer can leave a verdict in a comment.
   A repository that requires formal approval needs an eligible reviewer.
4. **Merge on green.** The PM checks that the verdict covers the current diff,
   the required CI checks pass, and branch protection permits the merge.
   The PM merges, then the writer marks its slice complete with
   `frens done "Parser change merged in #42"`. If the next PR must be up to
   date, its writer rebases and reruns the checks.

## Knowing when the PM is needed

| When | In the fren's pane | What the PM sees |
| --- | --- | --- |
| A decision is missing | `frens blocked "Which date format should the parser accept?"` | The reason in the lead's inbox and `blocked` in the roster. |
| The answer arrives | `frens working` | The roster returns to `working`. |
| A planned checkpoint is reached | `frens gate date-format --schema` | An inbox message and a roster status of `gated:date-format`. The command waits for a decision. |
| The slice is finished | `frens done "Date parser merged"` | A completion summary in the inbox and `done` in the roster. |

The PM can read `frens inbox` for unread events, including messages addressed
with `frens say lead "Ready for review"`. Reading advances the cursor. Use `frens inbox --peek`
to leave it in place. To wait for a completion, message to the lead, blocker,
or gate, run the following in the PM pane.

```sh
frens wait --for done,lead,blocked,gated
```

By default, `wait` watches for new events and skips the caller's own messages.
If a reply might already have landed, `frens wait --for lead --recent 10`
looks back ten seconds before waiting. It can return the same line twice,
and its time-of-day stamps can match a prior day on a multiday run. A match
prints the channel line. A timeout exits with status 3. Check `frens roster` for current status and `frens log`
for the conversation.

At the checkpoint above, the PM can run `frens release parser date-format`
after reviewing the proposed schema. Including the name guards against
clearing the wrong gate. To change direction, use
`frens rebuild parser "Keep the existing ISO date format and update the tests"`.
This releases the gate and returns the instruction to the waiting fren. If
the gate times out, the fren reports itself blocked.

## Worktrees and cleanup

`--worktree` starts the role on branch `frens/<role>` in
`~/.frens/worktrees/<run>-<role>`. Without it, the role starts in the run's
working directory by default. This makes a shared checkout convenient for
read-only work. Worktree creation is local to the host.

Once a writer reports `done` and has finished using its checkout, the PM can
run `frens cleanup --role parser` to reclaim just that role's worktree while
the rest of the team continues. Cleanup lists the worktrees and recorded
panes it will affect. It keeps a checkout when Git reports uncommitted changes
(including untracked, non-ignored files) or when no remote-tracking branch
contains its HEAD. Ordinary cleanup keeps the local branch.

Each fren's `done` is also its final acknowledgment. If any roster member
has yet to finish, `frens end` names the outstanding roles and leaves the tab
open. Once everyone is done, run it again to close the local team tab. The log
and any remaining worktrees stay available for review.

Use `frens runs` to find a closed run's ID. `frens log --run ID` reads the
conversation, and `frens cleanup --run ID` reclaims the remaining clean,
pushed worktrees. `frens rm ID` discards the run, including its recorded
worktrees and branches.

## How the team communicates

Each teammate receives its run ID, role, and hub address when it starts. A
`frens say` travels over Rex to the team's hub. The hub is the single writer
for channel events, roster updates, shared notes, and inbox entries during
the run. It records a message before queuing delivery to the recipient's pane.
The PM reads its inbox or the channel, so incoming messages leave its terminal
input alone.

- **Catch up.** `frens channel --tail 10` shows the roster and the last ten
  channel lines. `frens log` prints the plain log.
- **Share a decision.** `frens note date-format ISO` pins a fact for later
  teammates' briefs. Read it with `frens recall date-format`.
- **Share a file.** `frens put sample.json` returns a content-based handle.
  A teammate with access to the same run directory can read the original bytes
  with `frens get "$handle"`, using the handle it received.

Gate records and payloads live in the run directory and are accessed directly
by clients. For remote placement, `frens add` accepts `--host` to launch a
pane on another Rex host. Remote teammates need access to the run directory
to read team state. Cross-server delivery is unsupported. Close remote panes
on their host.

See `frens --help` for the command list and `frens add -h` for launch options.
