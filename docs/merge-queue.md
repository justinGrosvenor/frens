# Portable merge queue

A serialized, combination-tested merge queue built from a GitHub Actions workflow and a
small `gh`-driven processor. It is INDEPENDENT of GitHub's native merge queue: it never
uses the `merge_group` event and needs no native-queue configuration, so it works on any
plan and any repo, including personal-account repos and private repos not on Enterprise
Cloud. It is developed in frens (a Go repo), where the decision core is exhaustively
unit-tested and the offline `--state-file` plan is exercised on a committed fixture; a live
queued land in frens is a later step. It is designed to be ported to AverCare (a TS/bun monorepo) by
copy-translating one small pure function and reusing the same `gh` and `git` commands.

The base branch and the required check name are inputs, never hardcoded, so the same
processor serves `main` + `ci` in frens and `dev` + an aggregate CI gate in AverCare.

## What it does

PRs opt in by a label (default `queue:ready`). A single processor, serialized so only one
runs at a time, takes the oldest ready PR, brings it up to date on the base, waits for the
required check to go green on that combined state, merges it with an ordinary merge commit,
deletes the branch, and moves to the next ready PR. A PR whose check fails after the update
is removed from the queue with a comment, and the queue continues with the rest. The base
branch never receives a combination that was not observed green, and never two lands at
once.

## Prerequisites

Set all three before enabling the queue. An AverCare port must set each one explicitly.
Each item notes frens's current status; frens's token and workflow (item 2) are configured
when the queue workflow is added, not before.

1. Base-move closure (REQUIRED, pick exactly ONE):
   - enable strict "Require branches to be up to date before merging" branch protection on
     the base branch, OR
   - make the queue the exclusive writer to the base branch (no direct pushes or merges).

   This is required, not a recommendation. `gh pr merge` has no base compare-and-swap, so
   without it a PR that went green against an older base can still land after the base moved,
   putting an untested combination on the base. With strict up-to-date on, GitHub refuses the
   stale merge atomically at merge time; the processor then re-updates and re-tests. Branch
   protection is NOT an Enterprise feature: GitHub Free includes protected branches on PUBLIC
   repositories. On a free PRIVATE repo, where branch protection may be unavailable, use the
   exclusive-writer option instead. frens `main` has strict up-to-date on; AverCare enables it
   on `dev` where branch protection is available, otherwise uses the exclusive-writer option.

2. Token and the security boundary (REQUIRED):
   - Run the queue with a token that CAN trigger workflows and has `contents:write` and
     `pull-requests:write`. Prefer a GitHub App installation token over a personal access
     token: it is scoped, auditable, higher rate limit, and not tied to one person.
     The stock `GITHUB_TOKEN` does NOT trigger further workflow runs, so with it the
     combined-state check may never start and the post-merge drain may not re-trigger.
   - The security boundary has TWO layers, and both are required.
     - Workflow-definition provenance: the queue job must run ONLY from a workflow definition
       on the trusted base branch. A plain `pull_request` trigger runs the PR's OWN copy of the
       workflow YAML, and a same-repo PR run (every in-repo branch, not just forks) has the
       repository secrets in scope, so a PR could rewrite the workflow to drop its own guards
       and exfiltrate the write token. Pinning the processor checkout to the base does NOT close
       this: it protects the script, not the YAML that runs it. Trigger the queue only from
       `push` to the base, `schedule`, and `workflow_dispatch`, whose YAML is always
       base-sourced; do not use a plain `pull_request` trigger. (`pull_request_target` runs base
       YAML but is an easy footgun; avoid it unless you are certain no step ever fetches or runs
       PR content.)
     - Processor-code provenance: pin the workflow checkout to the base ref so the processor
       code also comes from the base, never from PR head content. PR code is exercised solely by
       the ordinary CI workflow, which does not hold the queue token.
   - REQUIRE the write token as an ENVIRONMENT secret on a protected environment whose deployment
     branches are limited to the base branch (for example `environment: merge-queue` restricted to
     `main`), referenced by the processor job. Do NOT use a plain repository secret: a repository
     secret is readable by every same-repo workflow run, so a PR could add a second workflow that
     reads it. A base-restricted environment secret is not, because GitHub evaluates the
     environment's branch rule against the EXECUTION ref, which for a `pull_request` is
     `refs/pull/N/merge` (never the base), so the environment and its secret are denied to any PR
     run. (This execution-ref evaluation shipped on 2025-12-08, announced 2025-11-07:
     https://github.blog/changelog/2025-11-07-actions-pull_request_target-and-environment-branch-protections-changes/
     On GitHub Enterprise Server, verify the deployed behavior rather than infer it from the
     announcement.) Base-restricted environments and environment secrets are available on all
     plans for public repos and on Pro, Team, and Enterprise for private repos. If a target
     cannot use environments, do not claim token isolation: instead limit same-repo push access to
     trusted collaborators and add a CODEOWNERS rule on `.github/workflows` so workflow changes
     require review, and document that as a trust prerequisite.

3. Check alignment, where branch protection is used (point `--check` at ONE aggregate gate):
   - Where branch protection requires checks, `--check` MUST name one required status that is
     green only when every required sub-check is green, and branch protection must require
     EXACTLY that aggregate. (With the exclusive-writer option and no required checks, there is
     no required-check set to align with and this item does not apply.)
   - Why: GitHub reports a PR's merge state as BLOCKED when any required check (including a
     sibling you did not name in `--check`) is merely PENDING. If `--check` points at one of
     several required contexts, a PR green on `--check` but waiting on a required sibling
     reads BLOCKED, and the processor would remove it from the queue even though it was
     healthy and just waiting. Point `--check` at the aggregate so `--check` green implies all
     sub-checks green, and BLOCKED can then only mean a real block such as a missing review.
   - frens has a single required check (`ci`), so this is automatic there. AverCare's `dev`
     requires several contexts, so add one aggregate status (a job that depends on all the
     others and reports a single context) and point `--check` at it.

## How the processor decides

The processor is split into a PURE decision core and a thin imperative shell. The core is
the thing you port; the shell is a handful of `gh` and `git` commands.

### The pure core

The core maps one candidate PR's state to the next action. It has no I/O, no clock, and no
globals, so it is unit-tested exhaustively and ports directly to another language.

State:
- `Check`: the required check's conclusion for the PR's CURRENT head commit
  (None, Pending, Success, or Failure). A still-running check is Pending, never Failure.
- `UpToDate`: whether the PR head already contains the current base tip.
- `Mergeable`: Clean, Conflict, or Blocked (ignoring up-to-dateness).
- `Attempts`: how many check re-runs have been spent on the current head commit.

Config:
- `Retries`: max check re-runs for a concluded failure before the PR is skipped (default 0).

Decision table (evaluated for the oldest ready PR):

1. Mergeable is Conflict -> Skip ("branch conflicts with base; rebase and re-add the label")
2. Mergeable is Blocked  -> Skip ("merge blocked by branch protection; satisfy reviews")
   (safe ONLY under prerequisite 3: `--check` equals the required-check set)
3. not UpToDate          -> UpdateBranch (merge base into head, push; starts the combined check)
4. Check is Failure and Attempts < Retries -> ReRequestCheck (re-run the failed check for the
   current head commit and bump Attempts; NOT UpdateBranch, which is a no-op when already up to
   date, and NOT WaitCheck, which would just re-observe the same failure)
5. Check is Failure and Attempts >= Retries -> Skip ("required check failed on the up-to-date
   branch")
6. Check is None or Pending -> WaitCheck (poll the check for the current head commit, bounded
   timeout)
7. Check is Success -> Merge

Invariant: Merge is returned ONLY when the PR is Clean, UpToDate, and Success. No None,
Pending, or Failure state, and no not-UpToDate or non-Clean state, can fall through to a
merge. The ordering is load-bearing: up-to-dateness is resolved before any check decision, so
a green check against a stale base is never acted on.

### The shell (gh and git)

- List ready PRs oldest-first:
  `gh pr list --label <label> --state open --json number,createdAt,headRefName,headRefOid --jq 'sort_by(.createdAt)'`
- Build State for one PR: read the head commit, whether head contains the base tip (git
  merge-base, or mergeStateStatus BEHIND), conflict/blocked status (mergeStateStatus DIRTY /
  BLOCKED), and the required check conclusion for that exact head commit (`gh pr checks` or
  `gh api` for the check-runs on the head SHA).
- UpdateBranch: `gh pr update-branch <n>` (merges base into the PR head; no force-push, so
  branch protection is satisfied and the merge topology is preserved).
- WaitCheck: poll the required check for the exact head commit until it concludes or the
  timeout fires. Set the timeout GENEROUSLY above the repo's max CI duration so a slow but
  green check is not evicted. A check that never concludes is a Skip (see outcome mapping),
  never a merge.
- ReRequestCheck: re-run the required check for the current head commit (for example
  `gh run rerun --failed`, or `gh api` to re-dispatch), bump Attempts, then WaitCheck again.
- Merge: `gh pr merge <n> --merge --delete-branch --match-head-commit <head>`. `--merge` keeps
  the combined topology (no squash). `--match-head-commit <head>` pins the merge to the exact
  commit observed green, so a push that lands between observe-green and merge aborts the merge
  instead of landing an untested commit.
- Skip: `gh pr edit <n> --remove-label <label>` then `gh pr comment <n> --body "<reason>"`.

The loop: pick the oldest ready PR, re-read its state FRESH, decide, execute, repeat until the
queue is drained. State is re-read immediately before every action, the merge most of all:
after the check goes green the shell re-reads and merges only if the decision is still Merge,
pinning `--match-head-commit` to the fresh head commit. That re-read is a cheap early-out that
skips a doomed merge when the base moved; the actual base-move guarantee is prerequisite 1, not
the re-read.

## Outcome mapping (do not collapse these)

Removing a PR from the queue (de-labeling) must happen ONLY when the PR itself is at fault.
Three outcomes stay distinct:

- WaitCheck timeout, Conflict, Blocked, or a concluded Failure past the retry budget -> SKIP:
  remove the label and comment. The PR leaves the queue until a human re-labels it.
- The re-confirm early-out finds the branch behind base, or (with strict up-to-date on) GitHub
  refuses the merge as behind -> RE-CONVERGE: keep the label, update, re-test. Never de-label.
- The `--match-head-commit` pin aborts the merge because the PR head moved -> RE-CONVERGE: keep
  the label, re-read the new head, re-test. Never de-label.

A behind base or a moved head is transient and not the PR's fault, so those never route through
Skip.

Recommended port shape: decide RE-CONVERGE vs SKIP from state, not from the merge error's text.
On any merge refusal, re-read fresh state and re-run the decision. If it has moved off Merge
(base moved -> UpdateBranch, head moved -> WaitCheck, now Blocked or Conflict -> Skip), that is
the re-converge, decided structurally. If the decision still says Merge yet the merge was
refused, that is the genuinely unexpected case: bounded-retry a few times, then surface. Matching
`gh` stderr strings is at most a log hint, never the authority, because that wording varies
across `gh` versions, shells, and locales.

## Why the base stays good (given the prerequisites)

The processor always updates and tests a PR on the current base before merging, and gates the
merge on the check for the exact post-update head commit. So the only thing that reaches the
base is a combination observed green. A base move between that test and the merge is prevented
by prerequisite 1 (strict up-to-date or an exclusive base writer). A head move is caught by
`--match-head-commit`. A failure removes that one PR and the queue continues, so a red
combination is never merged and the base is never left broken.

## Flaky checks

Only a concluded failure, timed out, or cancelled result counts as Failure; a running check is
Pending. A concluded failure de-labels immediately ("red means red"). A check that never
concludes is handled by the WaitCheck timeout (a Skip), kept distinct from a concluded failure.
`--retries` (default 0) bounds automatic re-runs of a concluded failure before skipping; raise
it only for genuinely noisy CI. A de-labeled PR re-enters the queue when a human re-adds the
label.

## Plan vs execute (no accidental merges)

The CLI mutates nothing unless you pass `--execute`. Three modes:

- Offline plan: `--state-file <f>` reads a JSON fixture (no network) and prints, per ready PR,
  the decided action and the exact command it would run. Deterministic; used by the port's own
  tests and as a network-free proof.
- Live plan (default): with no `--state-file` and no `--execute`, it reads live state through
  `gh` and `git` and prints the same plan, still mutating nothing.
- Execute: `--execute` performs the actions. This is the only mode that writes.

`--state-file` and `--execute` are mutually exclusive (the fixture is an offline plan source).
Run a plan before enabling the queue to confirm the decisions and the wiring.

## The workflow

`.github/workflows/merge-queue.yml` runs the processor on:

- `push` to the base branch, a `schedule` cron (every ~15 minutes, a safety net), and
  `workflow_dispatch`. It deliberately has NO `pull_request` or `pull_request_target` trigger
  (prerequisite 2, workflow-definition provenance): those would run a PR's own copy of the
  workflow YAML with secrets in scope. push, schedule, and dispatch all run the base branch's
  trusted definition. The `queue:ready` label is still the opt-in signal; the processor reads
  labeled PRs via `gh pr list`, so a newly labeled PR is picked up on the next push to the base
  or within the cron interval (about 15 minutes), not instantly. That latency is the deliberate
  cost of closing the provenance hole.
- `concurrency: { group: merge-queue, cancel-in-progress: false }` so at most one processor
  runs for the whole repo, and a running land is never interrupted.

Two provenance boundaries, matching prerequisite 2:

- CHECKOUT REF PINNED TO BASE. `actions/checkout` passes `ref: <base>`, so the processor code
  comes from the trusted base, not from any PR. Combined with the base-only trigger set above,
  neither PR-controlled code nor a PR-controlled workflow definition runs while the queue token
  is in scope. PR code is exercised solely by the ordinary CI workflow, which does not carry the
  queue token.
- TOKEN SCOPE. The token is a base-restricted environment secret (`environment: merge-queue`
  with deployment branches limited to the base), so it is unreadable from any run not on the
  base and from any workflow that does not name the environment; the default `GITHUB_TOKEN`
  stays `contents: read`. Configure the environment with the branch restriction only, not
  required reviewers (which would block the automated runs).

Safe on merge: landing the workflow does not start merging. It runs in PLAN mode (reads, prints,
no mutation) unless BOTH the queue token is set AND the `MERGE_QUEUE_EXECUTE` repository variable
is `true` (or a manual dispatch sets the `execute` input). With no token the job is inert and
just prints a notice. Enable execution only after observing the plan. The `--timeout` is set well
above the longest CI run so a slow but healthy check is not skipped.

Because the processor is idempotent and reads live state on every pass, it does not matter if
triggers are coalesced or a pending run is superseded; at least one run fires after the last
state change and re-converges from whatever the live state is.

## Porting to AverCare (TS/bun)

1. Translate the pure core (State, the action enum, and the decision table) to TypeScript. It
   is a direct, mechanical translation with the same ordering and the same invariant, and the
   same exhaustive cross-product test.
2. Reuse the shell commands above verbatim from a bun script; they are plain `gh` and `git`.
3. Pass `--base dev` and `--check <aggregate gate>` as inputs. Add the aggregate status job
   (prerequisite 3) and require exactly it in branch protection.
4. Set prerequisites 1 and 2 on `dev`: strict up-to-date (or an exclusive base writer), a GitHub
   App installation token stored as a base-restricted environment secret, base-only triggers
   (push to `dev` + schedule + workflow_dispatch, no plain `pull_request`), and the base-pinned
   checkout. Both provenance layers apply unchanged; same-repo PRs on AverCare's private repo
   carry secrets just as frens's do, so do not weaken the trigger set.

## Scale and limits

Throughput is one land per CI duration, because each PR is serialized and re-tested on the
latest base. That is inherent to combination-testing without the native queue's batching, and
is fine for frens and AverCare land rates. Speculative batching (test several stacked PRs
together and bisect on failure) is a possible future optimization and is deliberately out of
scope here, because the strictly serial version is simple and, given prerequisite 1, leaves the
base good.
