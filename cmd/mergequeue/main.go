// Command mergequeue is a portable, serialized, combination-tested merge queue.
//
// It is independent of GitHub's native merge queue: it never uses the merge_group
// event and needs no native-queue configuration, so it works on any plan and any repo
// (it is proven in frens, a Go repo, and designed to be ported to AverCare, a TS/bun
// monorepo). The base branch and the required check name are inputs, never hardcoded.
//
// This build ships the pure decision core (decide.go), the pure planner (planner.go),
// and an offline --dry-run that reads a state file and prints the planned actions. It
// performs NO mutations and has NO live gh calls, so nothing can merge yet; the live
// reads and the mutating shell (update/wait/rerequest/merge/skip) land in a later change.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

// runConfig holds the resolved command-line configuration. base and check are the
// repo-agnostic inputs; nothing about frens (or Go) is hardcoded.
type runConfig struct {
	Base      string
	Check     string
	Label     string
	Retries   int
	StateFile string
	DryRun    bool
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "mergequeue:", err)
		os.Exit(1)
	}
}

// run parses args, validates the configuration, and dispatches. It writes all normal
// output to out and returns an error for any failure, so it is directly testable.
func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("mergequeue", flag.ContinueOnError)
	fs.SetOutput(out)
	var cfg runConfig
	fs.StringVar(&cfg.Base, "base", "main", "base branch PRs land into")
	fs.StringVar(&cfg.Check, "check", "", "required check name that must be green on the combined state (required)")
	fs.StringVar(&cfg.Label, "label", "queue:ready", "queue opt-in label")
	fs.IntVar(&cfg.Retries, "retries", 0, "max check re-runs for a concluded failure before skipping")
	fs.StringVar(&cfg.StateFile, "state-file", "", "read queue state from this JSON file instead of live gh (dry-run only)")
	fs.BoolVar(&cfg.DryRun, "dry-run", false, "print the planned actions without mutating anything")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if cfg.Check == "" {
		return fmt.Errorf("--check is required (for example --check ci)")
	}
	// This build ships the decision core and an offline state-file dry-run only. Live
	// gh reads and the mutating actions land next, so there is no path that can merge.
	if !cfg.DryRun || cfg.StateFile == "" {
		return fmt.Errorf("this build supports only: --dry-run --state-file <file> (live mode is not wired yet, so nothing can merge)")
	}
	return dryRun(cfg, out)
}

// dryRun reads the state file, plans the queue, and prints the plan. It mutates nothing.
func dryRun(cfg runConfig, out io.Writer) error {
	data, err := os.ReadFile(cfg.StateFile)
	if err != nil {
		return fmt.Errorf("read state file: %w", err)
	}
	prs, err := parseQueue(data)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "DRY RUN (no mutations). base=%s check=%q label=%q retries=%d\n", cfg.Base, cfg.Check, cfg.Label, cfg.Retries)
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
