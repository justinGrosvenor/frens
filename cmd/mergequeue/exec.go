package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
)

// runner executes an external command (gh or git) and returns its trimmed stdout, or an
// error. Injecting this is what makes the live shell testable without a real GitHub: the
// tests supply a fake runner that returns scripted output and records the commands.
type runner interface {
	run(name string, args ...string) (string, error)
}

// cmdError carries a failed command's stderr so callers can classify the failure (for
// example a merge refused because the branch is behind, which must RE-CONVERGE rather than
// de-label the PR).
type cmdError struct {
	name   string
	args   []string
	stderr string
}

func (e *cmdError) Error() string {
	msg := e.stderr
	if msg == "" {
		msg = "(no stderr)"
	}
	return fmt.Sprintf("%s %s: %s", e.name, strings.Join(e.args, " "), msg)
}

// execRunner runs real commands via os/exec.
type execRunner struct{}

func (execRunner) run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		return out, &cmdError{name: name, args: args, stderr: strings.TrimSpace(stderr.String())}
	}
	return out, nil
}
