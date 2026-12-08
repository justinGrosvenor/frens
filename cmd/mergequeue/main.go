// Command mergequeue is a portable, serialized, combination-tested merge queue.
//
// It is independent of GitHub's native merge queue: it never uses the merge_group event and
// needs no native-queue configuration, so it works on any plan and any repo (proven in frens,
// a Go repo, and designed to be ported to AverCare, a TS/bun monorepo). The base branch and
// the required check name are inputs, never hardcoded. See docs/merge-queue.md.
//
// Modes:
//   - offline plan:  --state-file <f>            reads a JSON fixture, prints the plan, no I/O.
//   - live plan:     (default)                   reads live gh/git state, prints the plan, no mutation.
//   - live execute:  --execute                   performs update/wait/rerequest/merge/skip.
//
// This build is NOT wired to any workflow trigger; that is a later change.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

// runConfig holds the resolved command-line configuration. base and check are the
// repo-agnostic inputs; nothing about frens (or Go) is hardcoded.
type runConfig struct {
	Base      string
	Check     string
	Label     string
	Retries   int
	Timeout   time.Duration
	Poll      time.Duration
	StateFile string
	Execute   bool
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mergequeue:", err)
		os.Exit(1)
	}
}

// run parses args, validates the configuration, and dispatches. All normal output goes to out
// and every failure returns an error, so the offline and validation paths are directly testable
// (the live paths are tested against the processor with an injected runner).
func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("mergequeue", flag.ContinueOnError)
	fs.SetOutput(out)
	var cfg runConfig
	fs.StringVar(&cfg.Base, "base", "main", "base branch PRs land into")
	fs.StringVar(&cfg.Check, "check", "", "required check name that must be green on the combined state (required)")
	fs.StringVar(&cfg.Label, "label", "queue:ready", "queue opt-in label")
	fs.IntVar(&cfg.Retries, "retries", 0, "max check re-runs for a concluded failure before skipping")
	fs.DurationVar(&cfg.Timeout, "timeout", 30*time.Minute, "how long to wait for a check to conclude before skipping (set above max CI time)")
	fs.DurationVar(&cfg.Poll, "poll", 10*time.Second, "how often to poll a pending check")
	fs.StringVar(&cfg.StateFile, "state-file", "", "read queue state from this JSON file instead of live gh (offline plan; no mutation)")
	fs.BoolVar(&cfg.Execute, "execute", false, "perform mutations (live mode only; default is a plan that mutates nothing)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if cfg.Check == "" {
		return fmt.Errorf("--check is required (for example --check ci)")
	}

	if cfg.StateFile != "" {
		if cfg.Execute {
			return fmt.Errorf("--execute cannot be combined with --state-file (the state file is an offline plan source)")
		}
		return dryRun(cfg, out)
	}

	p := &processor{cfg: cfg, run: execRunner{}, out: out, sleep: time.Sleep, now: time.Now}
	if cfg.Execute {
		n, err := p.drain()
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "done: %d PR(s) merged\n", n)
		return nil
	}
	return p.planLive()
}

// dryRun reads the offline state file, plans the queue, and prints the plan. It mutates nothing
// and makes no network calls.
func dryRun(cfg runConfig, out io.Writer) error {
	data, err := os.ReadFile(cfg.StateFile)
	if err != nil {
		return fmt.Errorf("read state file: %w", err)
	}
	prs, err := parseQueue(data)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "DRY RUN (offline, no mutations). base=%s check=%q label=%q retries=%d\n", cfg.Base, cfg.Check, cfg.Label, cfg.Retries)
	if len(prs) == 0 {
		fmt.Fprintln(out, "queue empty: nothing to do (Done)")
		return nil
	}
	plan, err := planQueue(cfg, prs)
	if err != nil {
		return err
	}
	for _, line := range plan {
		fmt.Fprintln(out, line)
	}
	return nil
}
