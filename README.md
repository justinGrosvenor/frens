# frens

frens is a CLI for running a team of coding agents in the Rex terminal. Your current agent
session leads the team. Each teammate (a *fren*) gets a named role, a brief,
and a terminal pane you can step into. [Get Rex](https://www.superlogical.com/rex)

Use frens when a job has pieces that can move independently. One agent can
implement a parser while another checks its callers. They can ask each other
questions by role, pause for a decision, and send their findings back to the
lead. You can follow the handoff in one channel and see who still needs an
answer in the roster.

## Quickstart

Start with a read-only review of a repository. You'll need Git, Go 1.23 or
later, the Rex CLI, and a signed-in agent CLI on your PATH. The example uses
Claude Code.

Install the latest published build:

```sh
go install github.com/justinGrosvenor/frens@latest
export PATH="$(go env GOPATH)/bin:$PATH"
frens --version
```

Or build from source, which adds a version stamp:

```sh
git clone https://github.com/justinGrosvenor/frens.git
cd frens
./install.sh
export PATH="$HOME/.local/bin:$PATH"
frens --version
```

In a Rex agent pane, open the repository you want reviewed. Ask the agent to
run these commands. That pane becomes the project manager (PM).

```sh
frens init "Check whether a newcomer can follow our README"
frens add reader --harness cc --approvals manual \
  --brief "Read only. Report the first unclear setup step with frens done."
frens add checker --harness cc --approvals manual \
  --brief "Read only. Check the setup commands against source. Report with frens done."
frens roster
```

Rex opens a team tab. Watch the channel there, or return to the PM pane and
run `frens inbox` to read the reports as they arrive. When both roles show
`done` in the roster, run `frens end` to close the tab. The log stays on disk.

**Using the Claude Code plugin?** Install the PM skill, then enter
`/frens:frens 2 Review the README setup steps and report findings only.` in
a new Claude Code session in Rex. The skill briefs the teammates for you.
[Plugin setup](plugins/frens/README.md)

## Ship a change through review

For code changes, start from an up-to-date target branch. Give writers Git
access and a way to open pull requests, such as an authenticated GitHub CLI.
Configure branch protection and required checks on GitHub. The team handles
the handoffs, and GitHub enforces the repository's merge rules.

1. **Give each writer a worktree.** For example, run
   `frens add parser --worktree --approvals manual --brief "Implement the parser change, test it, and open a PR."`
   A review-only teammate can use the lead's checkout.
2. **Pause before a shared decision.** If the parser needs a new date format,
   the writer sends the proposal with `frens say lead "Use ISO dates in the parser output."`
   and runs `frens gate date-format --schema`. The PM reviews the proposal and
   runs `frens release parser date-format` to proceed or
   `frens rebuild parser "Keep the existing date format."` to change direction.
3. **Hand off a pull request.** The writer runs local checks, opens the PR,
   and sends its number with `frens say reviewer "PR #42 is ready."` The
   reviewer records findings or a verdict on the PR. After any fixes, the
   reviewer checks the revised diff. A team sharing one GitHub account can use
   a verdict comment. Formal approval requires an eligible reviewer.
4. **Land the reviewed change.** The PM checks the verdict and required CI
   results for the current revision before merging. Once it lands, the writer
   runs `frens done "Parser change merged in #42."`

### Queue reviewed pull requests

One PR renames a function while another adds a caller using the old name.
Both can pass CI on their own. This repository includes a portable GitHub
Actions workflow for that case. Once a maintainer enables queue execution,
the PM adds `queue:ready` after review. The queue processes one PR at a time,
brings its branch up to date with earlier merges, and checks the configured
CI result on that revision before merging. By default, a failed check takes the PR out
of the queue so the next can proceed.

To use it in another repository, choose the base branch and one CI check
that covers everything you require. Make the queue the sole writer to the base
branch or configure GitHub to require up-to-date PRs before merging. Follow
the guide to give the trusted workflow a GitHub App token or personal access
token that can trigger CI. The queue runs independently of GitHub's native
merge queue.
[Queue setup and porting guide](docs/merge-queue.md)

## Reference

### Work with the team

| From the pane | Command | Result |
| --- | --- | --- |
| Any role | `frens roster` | See each teammate's assignment, harness, pane, and status. |
| Any role | `frens channel --tail 10` | See the roster and the last ten channel lines. |
| Any role | `frens say all "The parser now accepts ISO dates."` | Send a message to the other teammates. |
| Teammate | `frens blocked "Which date format should we accept?"` | Mark the role blocked and send the question to the PM's inbox. Use `frens working` to resume. |
| PM | `frens inbox` | Read unread messages and completion reports. Use `--peek` to keep them unread. |
| PM | `frens wait --for done,lead,blocked,gated` | Wait for a teammate's completion, message to the lead, blocker, or gate. A timeout exits with status 3. |
| Any role | `frens note date-format ISO` | Save a decision for teammates added later. Read it with `frens recall date-format`. |
| Any role | `frens put sample.json` | Print a handle to share with a teammate, who can pass it to `frens get` to read the original bytes. |

In a loop, use plain `wait` for events that arrive after each call starts.
It skips the caller's own records. If a reply may already have arrived,
`frens wait --for lead --recent 10` first looks back ten seconds. Each call
searches its window independently. For unread reports, use `frens inbox`.

### Choose a harness and working directory

`frens add` can launch Claude Code (`cc`), Codex (`codex`), Antigravity
(`agy`), OpenCode (`opencode`), or Bash (`sh`). Use `--approvals manual` to
keep the harness's normal command approval behavior. The default is
`--approvals auto` for unattended work. Claude Code and Antigravity skip
permission prompts in that mode, and Codex runs with full filesystem access
and approvals disabled.

For Antigravity, check `agy login --status` on the destination host, then run
`frens add reader --harness agy --brief "Review the parser"`. The session
stays open for follow-up messages. Use `agy models` to choose a `--model` ID.
The harness uses the active login and supports neither `--account` nor
`frens fork`.

By default, teammates share the run's working directory. For a local writer,
`--worktree` creates branch `frens/<role>` from the checkout's current HEAD
in `~/.frens/worktrees/<run>-<role>`. Use a role whose branch name is available.

The hub records each team message in the channel before queuing pane
delivery. The PM reads incoming messages from its inbox. Run state, gate
records, and shared files live under `~/.frens/<run>`. The `--host HOST` option on `frens add`
places a pane on another Rex host. Message delivery stays on one Rex server.
Remote panes need access to the run directory to read team state, and their
host owns their cleanup.

### Close a run and reclaim worktrees

Once a writer reports `done` and leaves its checkout, the PM can run
`frens cleanup --role parser` while the rest of the team works. Cleanup
removes a worktree only when Git reports it clean and a remote-tracking
branch contains its HEAD. Ordinary cleanup keeps the local branch.

After all teammates report `done`, `frens end` closes the local team tab and
keeps the run and remaining worktrees. Use `frens runs` to find a run ID,
`frens log --run ID` to read its history, and `frens cleanup --run ID` to
reclaim its finished worktrees. To discard the run, including its recorded
worktrees and branches, use `frens rm ID`.

Run `frens --help` for the command list or `frens add -h` for launch options.
[PM playbook](plugins/frens/skills/frens/SKILL.md) · [CLI versions](docs/versioning.md)
