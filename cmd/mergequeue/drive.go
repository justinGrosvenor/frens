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
		st, headSHA, err := p.readState(pr)
		if err != nil {
			return err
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
	for i := 0; i < defaultMaxDrain; i++ {
		prs, err := p.readyPRs()
		if err != nil {
			return merged, err
		}
		if len(prs) == 0 {
			fmt.Fprintln(p.out, "queue drained: no ready PRs")
			return merged, nil
		}
		oc, err := p.drivePR(prs[0])
		if err != nil {
			return merged, err
		}
		if oc == outcomeMerged {
			merged++
		}
	}
	return merged, fmt.Errorf("drain exceeded %d iterations; stopping to avoid a loop", defaultMaxDrain)
}

// drivePR drives one PR to a terminal outcome (merged or skipped). It re-reads FRESH state at
// the top of every round, so the decision (and the merge in particular) always acts on the
// current head and base. Attempts is reset whenever the head SHA changes. A merge refused
// because the base or head moved re-converges (keeps the label, loops) rather than skipping.
func (p *processor) drivePR(pr prInput) (outcome, error) {
	attempts := 0
	lastSHA := ""
	for round := 0; round < defaultMaxRounds; round++ {
		st, headSHA, err := p.readState(pr)
		if err != nil {
			return 0, err
		}
		if headSHA != lastSHA {
			attempts = 0
			lastSHA = headSHA
		}
		st.Attempts = attempts
		a := Decide(st, Config{Retries: p.cfg.Retries})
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
				if isReconverge(err) {
					fmt.Fprintf(p.out, "PR #%d merge deferred (base or head moved); re-converging\n", pr.Number)
					continue
				}
				return 0, err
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
		st, sha, err := p.readState(pr)
		if err != nil {
			return false, err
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
