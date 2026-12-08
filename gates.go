package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ---- PM gates / checkpoints -----------------------------------------------
//
// A gate is a named checkpoint where a fren pauses for the PM's sign-off before
// going on — a schema review, a rebuild decision, any "stop and let me look"
// point. It is the raise-hand of attention.go taken one step further: `blocked`
// signals "I'm stuck", a gate signals "I'm deliberately parked here and I will
// not move until you clear me."
//
// The machinery is reused, not reinvented:
//   - the roster status goes through the existing `status` frame (the hub is the
//     single writer of roster.json), set to `gated:<name>`;
//   - the PM is pinged through the existing `say lead` frame, which records the
//     line on the channel AND drops it in the lead's inbox (drainLine's say case);
//   - the gated fren then BLOCKS, polling a gate record the way cmdWait polls the
//     channel, until the PM writes a release into that record.
//
// The gate record is a NEW per-role file in the run dir. Like the payload spool
// (see cmdPut), it is written directly by the client rather than through the
// single-writer hub: there is at most one writer at a time — the fren creates it
// once up front, and only the PM mutates it afterwards (release/rebuild), and the
// PM acts only after seeing the lead-inbox ping, i.e. strictly after the create.
// So it never races, and it needs no new drain frame (drain.go is the hub's file,
// off-limits here).
//
// `frens wait --for gated` would be the natural way for the PM to await a gate,
// but its matcher lives in attention.go (not ours to edit). Until a `gated` case
// is added there, gatePingLine is deliberately phrased to contain "is blocked",
// so the existing `blocked` matcher (and `lead`, via the "→ lead:" shape) catches
// a gate today with no change to attention.go.

const (
	// gateDefaultTimeout bounds how long a gated fren blocks waiting for release,
	// so a forgotten gate cannot wedge a pane forever. Overridable with --timeout.
	gateDefaultTimeout = 3600 * time.Second
	// gatePollInterval mirrors cmdWait's channel poll cadence.
	gatePollInterval = 300 * time.Millisecond
)

// GateRecord is the on-disk state of one fren's checkpoint. Kind is a hint
// surfaced to the PM ("schema", "rebuild", or "plain"). Released flips true when
// the PM clears the gate; Directive carries an optional rebuild-from-here message
// attached by `frens rebuild`. All state transitions run through the pure helpers
// below so they are unit-testable without a run dir.
type GateRecord struct {
	Role      string
	Name      string
	Kind      string
	Created   string
	Released  bool
	Directive string
}

// gateKind maps the --schema / --rebuild flags to a record Kind. The two flags
// are mutually exclusive; the plain checkpoint is the default.
func gateKind(schema, rebuild bool) string {
	switch {
	case schema:
		return "schema"
	case rebuild:
		return "rebuild"
	default:
		return "plain"
	}
}

// gateKindLabel renders a Kind for the human-facing ping to the PM.
func gateKindLabel(kind string) string {
	switch kind {
	case "schema":
		return "schema-review checkpoint"
	case "rebuild":
		return "rebuild checkpoint"
	default:
		return "checkpoint"
	}
}

// formatGate serializes a record to the on-disk key:value form. Directive is
// base64-encoded so a multi-line directive stays on a single line (and the record
// stays trivially line-parseable). Pure and the exact inverse of parseGate.
func formatGate(g GateRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "role: %s\n", g.Role)
	fmt.Fprintf(&b, "name: %s\n", g.Name)
	fmt.Fprintf(&b, "kind: %s\n", g.Kind)
	fmt.Fprintf(&b, "created: %s\n", g.Created)
	fmt.Fprintf(&b, "released: %t\n", g.Released)
	fmt.Fprintf(&b, "directive: %s\n", b64(g.Directive))
	return b.String()
}

// parseGate is the inverse of formatGate. Unknown keys are ignored (forward
// compatibility); a record with no role is rejected so a truncated or half-written
// file is skipped by the poll loop rather than mistaken for a real gate.
func parseGate(data string) (GateRecord, error) {
	var g GateRecord
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		switch key {
		case "role":
			g.Role = val
		case "name":
			g.Name = val
		case "kind":
			g.Kind = val
		case "created":
			g.Created = val
		case "released":
			g.Released = val == "true"
		case "directive":
			g.Directive = unb64(val)
		}
	}
	if g.Role == "" {
		return GateRecord{}, fmt.Errorf("gate record missing role")
	}
	return g, nil
}

// stillGated is the core predicate: a record holds its fren iff it has not been
// released. Trivial today, but it is the single place the "should this fren still
// be parked?" decision is made, so the poll loop and the release/rebuild commands
// can never drift apart on what "released" means.
func stillGated(g GateRecord) bool { return !g.Released }

// gateTimeoutNote is the reason recorded when a gate is abandoned on timeout: it
// both clears the gated status (the fren goes to `blocked`) and tells the PM the
// checkpoint went unanswered. Pure, so the "timed out" wording is pinned by test.
func gateTimeoutNote(name string, timeout time.Duration) string {
	return fmt.Sprintf("gate %q timed out after %s with no PM release", name, timeout)
}

// gatePingLine is the one-line escalation the PM sees in `frens inbox` and on the
// channel. It MUST contain the substring "is blocked" so attention.go's existing
// `blocked` matcher catches a gate via `frens wait --for blocked` with no change
// to that file (see the package comment). Pure, so that contract is unit-tested.
func gatePingLine(g GateRecord) string {
	return fmt.Sprintf("is blocked at gate %q (%s) — awaiting PM sign-off; release with `frens release %s %s`",
		g.Name, gateKindLabel(g.Kind), g.Role, g.Name)
}

// ---- run-dir plumbing (direct client I/O, like the payload spool) ----------

func gatesDir(r Run) string              { return filepath.Join(runDir(r.Run), "gates") }
func gatePath(r Run, role string) string { return filepath.Join(gatesDir(r), role+".gate") }

// writeGate persists a record atomically: it writes a temp file in the same dir
// and renames it over the final path. The rename is atomic on one filesystem, so
// a fren polling the record in waitForRelease never observes a half-written file
// (which would otherwise parse as a truncated record and be skipped — or worse,
// read as not-yet-released mid-rewrite). The temp name is distinct from the
// `<role>.gate` readGate looks for, so a leftover temp from a crash is ignored.
func writeGate(r Run, g GateRecord) error {
	if err := os.MkdirAll(gatesDir(r), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(gatesDir(r), g.Role+".gate.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(formatGate(g)); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	// CreateTemp makes the file 0600; match the run dir's other 0644 state.
	if err := os.Chmod(tmpName, 0o644); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, gatePath(r, g.Role)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// readGate loads a role's current gate record, or (zero, false) if none exists or
// it is unparseable.
func readGate(r Run, role string) (GateRecord, bool) {
	data, err := os.ReadFile(gatePath(r, role))
	if err != nil {
		return GateRecord{}, false
	}
	g, err := parseGate(string(data))
	if err != nil {
		return GateRecord{}, false
	}
	return g, true
}

// waitForRelease polls a gate record until it is released or the deadline passes.
// It performs no coms (no hub pushes), so it is testable in-process: a goroutine
// writing a released record stands in for the PM. A zero deadline blocks forever.
func waitForRelease(path string, deadline time.Time, poll time.Duration) (GateRecord, bool) {
	for {
		if data, err := os.ReadFile(path); err == nil {
			if g, err := parseGate(string(data)); err == nil && !stillGated(g) {
				return g, true
			}
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return GateRecord{}, false
		}
		time.Sleep(poll)
	}
}

// ---- commands --------------------------------------------------------------

// cmdGate parks the calling fren at a named checkpoint: it records the gate, sets
// the roster status to `gated:<name>` via the hub, pings the lead's inbox, and
// then BLOCKS until the PM releases it (or the timeout fires). On release it
// prints the outcome — including any rebuild directive the PM attached — and
// returns so the fren's turn resumes; the PM owns flipping the roster back to
// working (see cmdRelease/cmdRebuild).
func cmdGate(args []string) {
	pos, fl := parse(args, "schema", "rebuild")
	mustFlags(fl, "schema", "rebuild", "timeout", "run")
	if len(pos) != 1 {
		die("usage: %s", usage["gate"])
	}
	name := pos[0]
	mustToken("name", name)
	schema, rebuild := fl["schema"] == "true", fl["rebuild"] == "true"
	if schema && rebuild {
		die("--schema and --rebuild are mutually exclusive")
	}
	timeout := gateDefaultTimeout
	if v := fl["timeout"]; v != "" {
		if n := atoiPositive(v); n > 0 {
			timeout = time.Duration(n) * time.Second
		} else {
			die("--timeout wants a positive integer (got %q)", v)
		}
	}

	r := loadRun(fl["run"])
	me := resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	mustToken("role", me)

	g := GateRecord{
		Role:    me,
		Name:    name,
		Kind:    gateKind(schema, rebuild),
		Created: time.Now().UTC().Format(time.RFC3339),
	}
	// Create the record fresh (Released=false), overwriting any stale record from
	// a previous gate so a released record never short-circuits a new checkpoint.
	if err := writeGate(r, g); err != nil {
		die("writing gate record: %v", err)
	}
	// Roster status via the existing status path (hub is the single writer).
	push(r, fmt.Sprintf("status %s gated:%s %s", me, name, b64("")))
	// Ping the PM: recorded on the channel and dropped in the lead's inbox by the
	// drain's say handler. Phrased to also satisfy attention.go's `blocked` matcher.
	push(r, fmt.Sprintf("say %s lead %s", me, b64(gatePingLine(g))))

	fmt.Printf("%s gated at %q (%s) — blocking for PM release (timeout %s)\n",
		me, name, gateKindLabel(g.Kind), timeout)

	released, ok := waitForRelease(gatePath(r, me), time.Now().Add(timeout), gatePollInterval)
	if !ok {
		// The gate was never released. Clear the `gated:<name>` roster status so it
		// does not read gated forever, and raise a hand to the PM: an unanswered
		// gate is a stuck state, exactly what `blocked` is for (it also lands in the
		// lead's inbox). Phrased with "timed out" so it is unmistakable in the log.
		push(r, fmt.Sprintf("status %s blocked %s", me, b64(gateTimeoutNote(name, timeout))))
		fmt.Printf("(gate %q still held after %s — no release; marked blocked for the PM)\n", name, timeout)
		os.Exit(3)
	}
	if d := strings.TrimSpace(released.Directive); d != "" {
		fmt.Printf("gate %q released with a rebuild directive — proceed from here:\n%s\n", name, d)
	} else {
		fmt.Printf("gate %q released — proceeding\n", name)
	}
}

// cmdRelease clears a fren's gate so it proceeds. The optional name guards against
// releasing the wrong checkpoint. It also flips the fren's roster status back to
// working through the hub, so the release is traced on the channel even if the
// fren's gate process has since died.
func cmdRelease(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	if len(pos) < 1 {
		die("usage: %s", usage["release"])
	}
	role := pos[0]
	mustToken("role", role)
	r := loadRun(fl["run"])

	g, ok := readGate(r, role)
	if !ok || !stillGated(g) {
		fmt.Printf("(no active gate for %s)\n", role)
		return
	}
	if len(pos) > 1 && pos[1] != g.Name {
		die("%s is gated at %q, not %q", role, g.Name, pos[1])
	}
	g.Released = true
	if err := writeGate(r, g); err != nil {
		die("writing gate record: %v", err)
	}
	push(r, fmt.Sprintf("status %s working %s", role, b64("")))
	fmt.Printf("released %s's gate %q\n", role, g.Name)
}

// cmdRebuild sends a rebuild-from-here directive to a gated fren: it records the
// directive in the gate record (so the fren's blocking gate call prints it on
// return, reliably), delivers it to the fren's pane and logs it via the hub `say`
// path (pane + channel + the fren's inbox), and clears the gate so the fren acts.
func cmdRebuild(args []string) {
	pos, fl := parse(args)
	mustFlags(fl, "run")
	if len(pos) < 2 {
		die("usage: %s", usage["rebuild"])
	}
	role := pos[0]
	mustToken("role", role)
	directive := strings.TrimSpace(strings.Join(pos[1:], " "))
	if directive == "" {
		die("rebuild directive is empty")
	}
	r := loadRun(fl["run"])

	g, ok := readGate(r, role)
	if !ok || !stillGated(g) {
		die("%s has no active gate to rebuild", role)
	}
	g.Released = true
	g.Directive = directive
	if err := writeGate(r, g); err != nil {
		die("writing gate record: %v", err)
	}
	// Deliver to the fren's pane and record it (channel + the fren's inbox) via the
	// single-writer hub — never a direct pane/channel write.
	from := resolveFrom(env("FRENS_ME"), env("REX_BLOCK"), loadRoster(r))
	push(r, fmt.Sprintf("say %s %s %s", from, role, b64("[rebuild] "+directive)))
	push(r, fmt.Sprintf("status %s working %s", role, b64("")))
	fmt.Printf("sent rebuild directive to %s (gate %q): %s\n", role, g.Name, oneline(directive))
}

// atoiPositive parses a non-negative decimal int, returning -1 on any malformed
// input. Small local helper so the flag parsing above stays readable.
func atoiPositive(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	if s == "" {
		return -1
	}
	return n
}
