package main

import (
	"fmt"
	"io"
	"time"
)

// Safety bounds so a stuck PR or a pathological queue cannot spin forever.
const (
	defaultMaxRounds = 200 // per-PR actions before giving up
	defaultMaxDrain  = 100 // PRs processed per run before giving up
	maxMergeRefusals = 3   // merges refused while state still says Merge, before surfacing
)

// processor runs the live shell: it reads state and executes actions through an injectable
// runner, so the whole loop is testable without a real GitHub. Mutations happen only when the
// caller invokes drain (the --execute path); planLive reads and prints, mutating nothing.
type processor struct {
	cfg   runConfig
	run   runner
	out   io.Writer
	sleep func(time.Duration)
	now   func() time.Time
}

// outcome is how driving one PR ended.
type outcome int

const (
	outcomeMerged outcome = iota
	outcomeSkipped
	outcomeDeferred // left in the queue untouched (for example retargeted off base); retry later
)

// planLive reads live state for each ready PR and prints the action Decide would take,
// mutating nothing. It is the safe default for live mode (no --execute).
func (p *processor) planLive() error {
	prs, err := p.readyPRs()
	if err != nil {
		return err
	}
	fmt.Fprintf(p.out, "LIVE PLAN (no mutations; pass --execute to act). base=%s check=%q label=%q retries=%d\n",
		p.cfg.Base, p.cfg.Check, p.cfg.Label, p.cfg.Retries)
	if len(prs) == 0 {
		fmt.Fprintln(p.out, "queue empty: nothing to do")
		return nil
	}
	for i, pr := range prs {
		st, headSHA, baseRef, err := p.readState(pr)
		if err != nil {
			return err
		}
		if baseRef != p.cfg.Base {
			fmt.Fprintf(p.out, "PR #%d (%s) -> deferred (targets %s, not base %s)\n", pr.Number, pr.HeadRefName, baseRef, p.cfg.Base)
			continue
		}
		pr.HeadRefOid = headSHA
		a := Decide(st, Config{Retries: p.cfg.Retries})
		if i == 0 {
			fmt.Fprintf(p.out, "PR #%d (%s) [oldest ready] -> %s: %s\n", pr.Number, pr.HeadRefName, a.Kind, commandFor(p.cfg, pr, a))
			continue
		}
		fmt.Fprintf(p.out, "PR #%d (%s) -> %s on its turn (serialized; re-decided on fresh state)\n", pr.Number, pr.HeadRefName, a.Kind)
	}
	return nil
}

// drain processes the queue one PR at a time, oldest-first, re-listing after each PR so a
// merged or skipped PR drops out and the next oldest surfaces. It returns the number merged.
func (p *processor) drain() (int, error) {
	merged := 0
	deferred := map[int]bool{}
	for i := 0; i < defaultMaxDrain; i++ {
		prs, err := p.readyPRs()
		if err != nil {
			return merged, err
		}
		// Take the oldest ready PR we have not deferred this run. Merged and skipped PRs drop
		// out of the next listing on their own; a deferred PR (for example retargeted off base)
		// keeps its label, so we skip it here to avoid reprocessing it in a loop.
		var next *prInput
		for j := range prs {
			if !deferred[prs[j].Number] {
				next = &prs[j]
				break
			}
		}
		if next == nil {
			fmt.Fprintln(p.out, "queue drained: no ready PRs")
			return merged, nil
		}
		oc, err := p.drivePR(*next)
		if err != nil {
			return merged, err
		}
		switch oc {
		case outcomeMerged:
			merged++
		case outcomeDeferred:
			deferred[next.Number] = true
		}
	}
	return merged, fmt.Errorf("drain exceeded %d iterations; stopping to avoid a loop", defaultMaxDrain)
}

// drivePR drives one PR to a terminal outcome (merged or skipped). It re-reads FRESH state at
// the top of every round, so the decision (and the merge in particular) always acts on the
// current head and base. Attempts is reset whenever the head SHA changes. A refused merge is
// classified STRUCTURALLY, not from the error text: drivePR re-reads and re-runs Decide, and
// re-converges (keeps the label, loops) whenever the fresh decision has moved off Merge.
func (p *processor) drivePR(pr prInput) (outcome, error) {
	attempts := 0
	lastSHA := ""
	mergeRefusals := 0
	for round := 0; round < defaultMaxRounds; round++ {
		st, headSHA, baseRef, err := p.readState(pr)
		if err != nil {
			return 0, err
		}
		if baseRef != p.cfg.Base {
			// Retargeted off the configured base after it was listed. Not the PR's fault and
			// possibly transient, so leave the label in place and defer; the next run's
			// base-filtered listing drops it unless it is retargeted back onto the base.
			fmt.Fprintf(p.out, "PR #%d deferred: targets %s, not base %s (label left in place)\n", pr.Number, baseRef, p.cfg.Base)
			return outcomeDeferred, nil
		}
		if headSHA != lastSHA {
			attempts = 0
			lastSHA = headSHA
		}
		st.Attempts = attempts
		a := Decide(st, Config{Retries: p.cfg.Retries})
		if a.Kind != ActMerge {
			mergeRefusals = 0 // only consecutive still-Merge-yet-refused refusals count toward the bound
		}
		switch a.Kind {
		case ActSkip:
			if err := p.skip(pr, a.Reason); err != nil {
				return 0, err
			}
			fmt.Fprintf(p.out, "PR #%d skipped: %s\n", pr.Number, a.Reason)
			return outcomeSkipped, nil
		case ActUpdateBranch:
			fmt.Fprintf(p.out, "PR #%d updating onto %s\n", pr.Number, p.cfg.Base)
			if err := p.updateBranch(pr); err != nil {
				return 0, err
			}
		case ActReRequestCheck:
			fmt.Fprintf(p.out, "PR #%d re-running %q (retry %d of %d)\n", pr.Number, p.cfg.Check, attempts+1, p.cfg.Retries)
			if err := p.reRequest(pr, headSHA); err != nil {
				return 0, err
			}
			attempts++
		case ActWaitCheck:
			concluded, err := p.waitCheck(pr, headSHA)
			if err != nil {
				return 0, err
			}
			if !concluded {
				reason := fmt.Sprintf("required check %q did not conclude within %s", p.cfg.Check, p.cfg.Timeout)
				if err := p.skip(pr, reason); err != nil {
					return 0, err
				}
				fmt.Fprintf(p.out, "PR #%d skipped: %s\n", pr.Number, reason)
				return outcomeSkipped, nil
			}
		case ActMerge:
			if err := p.merge(pr, headSHA); err != nil {
				// Do NOT classify the refusal by stderr text. Re-converge STRUCTURALLY by
				// looping: the top of the loop re-reads fresh state and re-runs Decide, which
				// handles every transient cause on its own (base moved -> UpdateBranch, head
				// moved -> WaitCheck, now Blocked or Conflict -> Skip, retargeted off base ->
				// the baseRef defer check above). mergeRefusals (reset above whenever the
				// decision is not Merge) bounds ONLY the genuinely-unexpected case: fresh state
				// still says Merge yet the merge keeps being refused. isReconverge is a
				// diagnostic hint only, never the authority.
				mergeRefusals++
				if mergeRefusals > maxMergeRefusals {
					return 0, fmt.Errorf("pr #%d: merge refused %d times in a row while state still indicated mergeable; giving up: %w", pr.Number, mergeRefusals, err)
				}
				hint := ""
				if isReconverge(err) {
					hint = " (base or head moved)"
				}
				fmt.Fprintf(p.out, "PR #%d merge refused%s; re-reading and re-deciding on fresh state (refusal %d of %d)\n", pr.Number, hint, mergeRefusals, maxMergeRefusals)
				continue
			}
			fmt.Fprintf(p.out, "PR #%d merged (pinned %s)\n", pr.Number, headSHA)
			return outcomeMerged, nil
		}
	}
	return 0, fmt.Errorf("pr #%d did not resolve within %d rounds", pr.Number, defaultMaxRounds)
}

// waitCheck polls the required check for the given head SHA until it concludes or the timeout
// fires. If the head moves while waiting it returns concluded=true so the caller re-reads and
// re-decides on the new head. A timeout returns concluded=false, which the caller turns into a
// Skip (never a merge).
func (p *processor) waitCheck(pr prInput, headSHA string) (bool, error) {
	deadline := p.now().Add(p.cfg.Timeout)
	for {
		st, sha, baseRef, err := p.readState(pr)
		if err != nil {
			return false, err
		}
		if baseRef != p.cfg.Base {
			return true, nil // retargeted mid-wait: let the main loop re-read and defer
		}
		if sha != headSHA {
			return true, nil // head moved: let the main loop re-decide on fresh state
		}
		if st.Check != CheckNone && st.Check != CheckPending {
			return true, nil // concluded (success or failure)
		}
		if !p.now().Before(deadline) {
			return false, nil // timeout
		}
		p.sleep(p.cfg.Poll)
	}
}
