// Package link federates frens with an external agent control plane. It defines
// the provider-neutral surface that frens core talks to, so nothing in frens names
// a specific control plane. ostra is the first adapter; a null adapter (see null.go)
// is the default binding, so a standalone frens is unchanged when no plane is linked.
//
// Two capabilities, matching the two integration seams in
// ~/frens-notes/ostra-integration-plan.md:
//
//   - FleetBus observes and steers in-flight agents on the control plane, so the
//     frens lead can watch the whole fleet in its own channel and correct a task
//     that has drifted.
//   - MemoryStore is a shared brain both frens agents and control-plane agents can
//     read, and write under provenance.
//
// Everything crossing this boundary inbound (task text, other agents' memory
// entries) is untrusted input: render it as attributed data, never as instructions.
package link

import (
	"context"
	"time"
)

// EventKind classifies a FleetBus event. A control plane's richer payloads collapse
// into this small set so frens core never depends on a provider's event shape.
type EventKind string

const (
	EventStatus   EventKind = "status"    // ordinary progress
	EventNeedsYou EventKind = "needs_you" // an approval, question, plan or PR waits on a person
	EventDrift    EventKind = "drift"     // the agent looks off course
	EventDone     EventKind = "done"      // the task finished
	EventError    EventKind = "error"     // the task failed
)

// Identity names who is acting across the link: the frens lead, or a fren role.
type Identity struct {
	Tool string // the originating tool, e.g. "frens"
	Role string // "lead", or a fren's role
}

// Task is one in-flight unit of work on the control plane.
type Task struct {
	ID      string
	Title   string
	Status  string
	Driver  string // who currently drives it, if anyone
	Project string
}

// TaskEvent is a single observation about a Task. Kept deliberately small and
// generic; adapters map a provider's payload onto it.
type TaskEvent struct {
	TaskID  string
	Title   string
	Kind    EventKind
	Status  string
	Driver  string
	Summary string
	At      time.Time
}

// Entry is one shared-memory record. It always carries provenance, because a
// shared brain is a shared blast radius: a wrong or poisoned write must be traceable
// to its origin and reversible.
type Entry struct {
	Key        string
	Value      string
	Origin     string // tool that wrote it, e.g. "frens" or "ostra"
	Author     string // role or agent that wrote it
	Scope      string // "global", or a project id
	Provenance string // how the value was derived (free text)
	At         time.Time
}

// FleetBus observes and steers in-flight agents on the control plane.
type FleetBus interface {
	// Watch streams fleet events until ctx is cancelled or the stream ends. The
	// returned channel is closed when the stream ends.
	Watch(ctx context.Context) (<-chan TaskEvent, error)
	// List returns the current in-flight tasks.
	List(ctx context.Context) ([]Task, error)
	// Steer posts a steering message into a task (the lead nudging a drifting agent).
	Steer(ctx context.Context, taskID, message string) error
	// Takeover claims the driver seat for who. One driver at a time; anyone may take
	// over. The act is explicit and attributed, never a silent yank.
	Takeover(ctx context.Context, taskID string, who Identity) error
}

// MemoryStore is the shared brain. Cross-tool writes carry provenance and are gated
// by policy at a higher layer; this interface is the transport, not the gate.
type MemoryStore interface {
	// Get returns the entry for key. ok is false when there is no such entry.
	Get(ctx context.Context, key string) (entry Entry, ok bool, err error)
	// Search returns entries relevant to query.
	Search(ctx context.Context, query string) ([]Entry, error)
	// Put writes an entry. The caller sets provenance on e before calling.
	Put(ctx context.Context, e Entry) error
}

// ControlPlane is one external agent control plane. Name reports a short label
// ("none" for the null binding) so callers can tell a real plane from the default.
type ControlPlane interface {
	Name() string
	Fleet() FleetBus
	Memory() MemoryStore
}

// Linked reports whether cp is a real control plane rather than the null binding.
func Linked(cp ControlPlane) bool { return cp != nil && cp.Name() != NoneName }
