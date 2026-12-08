# Portable merge queue

The included GitHub Actions workflow processes reviewed pull requests one at a
time. If two changes pass CI separately, the second still has to pass against
a base that includes the first. The processor uses Git and the GitHub CLI and
runs independently of GitHub's native merge queue.

Label a same-repository PR with `queue:ready` to opt in. The processor lists
open PRs for the configured base and label, fetches their head branches from
`origin`, and checks the target again while processing each PR. In frens
the base is `main` and the named check is `ci`.

In execute mode the processor takes the oldest PR in its ready list, updates
the branch if needed, and waits for the named check on the current revision.
It requests a merge commit and branch deletion on success. On a failed check
with no retries remaining, it removes the label, comments on the PR, and
continues with the remaining queue.

## Prerequisites

Configure the following before enabling execution.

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
   - Run both the workflow definition and processor from trusted code. A
     `pull_request` workflow can use YAML from the PR merge ref. On GitHub.com,
     `pull_request_target` uses the default branch's definition but can expose
     secrets if a step runs PR code. The queue uses base pushes, scheduled runs
     and manual dispatch. Its job checks the execution ref and checks out the
     base. PR code runs in ordinary CI.
   - In repository settings, create the `merge-queue` environment. Choose
     **Selected branches and tags**, add one **Branch** rule with the exact
     base name (for example `main`), and leave the tag list empty. A wildcard
     would admit other refs. Store `MERGE_QUEUE_TOKEN` only as an environment
     secret. The job's `if` guard applies to the checked-in workflow. The
     environment enforces which ref can receive the credential even when a
     different ref supplies the YAML.
     [GitHub environment setup](https://docs.github.com/en/actions/how-tos/deploy/configure-and-manage-deployments/manage-environments)
   - GitHub.com evaluates the environment rule against the execution ref. A
     `pull_request` run uses `refs/pull/N/merge`, which falls outside the
     exact base-branch rule. On GitHub Enterprise Server, verify that the
     installed version applies the same rule before enabling execution.
     [GitHub's December 2025 change](https://github.blog/changelog/2025-11-07-actions-pull_request_target-and-environment-branch-protections-changes/)
   - Where environment secrets are unavailable, a repository-secret port
     requires trusting everyone who can push a same-repository workflow with
     the credential. Limit write access accordingly and require code-owner
     review for changes to `.github/workflows/` where supported. Review at
     merge time does not isolate a repository secret during PR runs.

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
  `gh pr list --base <base> --label <label> --state open --json number,createdAt,headRefName,headRefOid --jq 'sort_by(.createdAt)'`
- Read the head, target branch, merge state and check rollup with `gh pr view`. Use
  `git merge-base` to determine whether the head contains the fetched base tip.
- For a branch behind the base, `gh pr update-branch <n>` merges its target
  branch into the PR branch. Poll the named check on the updated head. Set
  the timeout above the longest CI run you intend to wait for.
- With retries enabled, find an Actions run on the head with `gh run list`
  and request `gh run rerun <run-id> --failed`. The implementation selects
  the most recent run returned for that commit. Leave retries at zero if
  several workflows run on the commit and a rerun must target a specific one.
- Merge using `gh pr merge <n> --merge --delete-branch --match-head-commit <head>`.
  GitHub checks the expected PR head when accepting the merge.
- To remove a candidate, run `gh pr edit <n> --remove-label <label>` and
  `gh pr comment <n> --body "<reason>"`.

## When a PR stays in the queue

If a fresh read finds that a PR now targets another branch, the processor
defers it and leaves its label in place. GitHub accepts an expected head
commit on merge but has no expected target branch argument. Keep the target
stable between the final read and the merge request.

On a failed check with no retries left, a conflict, a blocked merge state,
or a check timeout, the processor removes the label and comments on the PR.
It then looks for the next ready PR.

If the branch falls behind, the processor updates and checks it again. If
GitHub refuses the merge, the Go shell inspects the error. For recognized
messages about a moved head or base it keeps the label and reads fresh
state. An unrecognized error stops the run for inspection.
[Processor loop](../cmd/mergequeue/drive.go)

For a port, read fresh PR state after a merge refusal and run the decision
again. A moved head needs its own check, and a branch behind the base needs
an update. If the state still permits a merge, bound any retries and report
the refusal. Use the error text for diagnostics. Its wording can vary with
the GitHub CLI version or locale.

## What the check covers

The queue binds the merge to the head commit it checked. Requiring up-to-date
PRs or making the queue the sole writer to the base keeps the tested base
current through the merge. CI determines what regressions this detects.

GitHub check-run conclusions `SUCCESS`, `NEUTRAL`, and `SKIPPED` satisfy the
processor. For an aggregate CI gate, make sure the job runs even if a
dependency fails or skips, and reports failure whenever required work did
not pass. A legacy commit status must report `SUCCESS`.

The default retry budget is zero. A failed check removes the PR from the
queue. With `--retries` enabled, the processor requests a rerun of failed
jobs for an Actions run on the current head. A pending or missing check has
a separate timeout. To return a corrected PR to the queue, re-add its label.

## Plan vs execute (no accidental merges)

The processor changes GitHub pull requests only in execute mode.

- Offline plan: `--state-file <f>` reads a JSON fixture (no network) and prints the
  planned actions.
- Live plan (default): with no `--state-file` and no `--execute`, it reads live state through
  `gh` and `git` and prints a plan. The fetch updates local Git refs.
- Execute: `--execute` performs the actions. The run can update branches, remove queue labels, comment on PRs, and merge.

`--state-file` and `--execute` are mutually exclusive (the fixture is an offline plan source).
Run a plan before enabling the queue to confirm the decisions and the wiring.

## The workflow

The label marks membership. The next processor run reads the ready list.
The workflow uses a single concurrency group with `cancel-in-progress: false`.
Its three triggers select workflow code differently.

| Trigger | Workflow definition | When the queue job runs |
| --- | --- | --- |
| Push to the base branch | Pushed ref | The job allows the configured base. |
| Schedule (every 15 minutes) | Repository default branch | The default branch must also be the configured base to pass the job's ref guard. |
| Manual dispatch | Ref selected by the caller | Dispatch on the base. The checked-in job guards that ref, and the environment separately limits access to its secret. |

The job checks out the configured base for the processor and uses a
read-only default `GITHUB_TOKEN`. A push or schedule can run unattended
when the environment permits the base and has no required human reviewer.
[Workflow source](../.github/workflows/merge-queue.yml)

With no `MERGE_QUEUE_TOKEN`, the job prints an inactive notice. With the
credential configured, the default mode prints a plan. To enable writes,
set the repository variable `MERGE_QUEUE_EXECUTE` to `true` or select
`execute` for a manual dispatch on the base. Review a plan before enabling
execution.

## Porting to AverCare (TS/bun)

1. Translate the pure core (State, the action enum, and the decision table) to TypeScript. It
   is a direct, mechanical translation with the same ordering and the same invariant, and the
   same exhaustive cross-product test.
2. Reuse the shell commands above verbatim from a bun script; they are plain `gh` and `git`.
3. Pass `--base dev` and `--check <aggregate gate>` as inputs. Filter open PRs
   by label and target `dev`, and recheck the target on each fresh read. An
   older port with only a label filter needs a dedicated label used exclusively
   on PRs targeting `dev`. Configure the aggregate CI check per prerequisite 3.
4. Set prerequisites 1 and 2 on `dev`. In the workflow, update the push branch,
   the job's `github.ref` guard, and `BASE` to match. Update `CHECK` and set
   the environment's single Branch rule to `dev`. If the default branch is
   different, the scheduled run skips the guarded job. Use a push to `dev` or
   dispatch the installed workflow with
   `gh workflow run merge-queue.yml --ref dev`.

## Scale and limits

Throughput is one land per CI duration, because each PR is serialized and re-tested on the
latest base. That is inherent to combination-testing without the native queue's batching, and
is fine for frens and AverCare land rates. Speculative batching (test several stacked PRs
together and bisect on failure) is a possible future optimization and is deliberately out of
scope here, because the strictly serial version is simple and, given prerequisite 1, leaves the
base good.
