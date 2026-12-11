package link

import (
	"context"
	"errors"
	"testing"
)

// The local adapter is a real shared brain: a write is durable and readable back
// with its provenance, search matches by substring, and a missing key is absent
// rather than an error.
func TestLocalMemoryRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // isolate ~/.frens/link-local to the test

	cp, err := Local()
	if err != nil {
		t.Fatalf("Local(): %v", err)
	}
	if cp.Name() != LocalName {
		t.Fatalf("Name = %q, want %q", cp.Name(), LocalName)
	}
	if !Linked(cp) {
		t.Fatalf("local adapter must report as linked")
	}

	ctx := context.Background()
	mem := cp.Memory()

	if _, ok, err := mem.Get(ctx, "missing"); ok || err != nil {
		t.Fatalf("Get(missing) = ok %v err %v, want false nil", ok, err)
	}

	want := Entry{Key: "sleep.model", Value: "nights resolve by source precedence", Origin: "frens", Author: "lead", Provenance: "decision 2026-12"}
	if err := mem.Put(ctx, want); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, ok, err := mem.Get(ctx, "sleep.model")
	if err != nil || !ok {
		t.Fatalf("Get = ok %v err %v, want true nil", ok, err)
	}
	if got.Value != want.Value || got.Origin != "frens" || got.Author != "lead" {
		t.Errorf("Get returned %+v, want value/origin/author preserved", got)
	}
	if got.At.IsZero() {
		t.Errorf("Put must stamp At when zero")
	}

	// A fresh handle sees the persisted write (durable, not in-process only).
	cp2, err := Local()
	if err != nil {
		t.Fatalf("Local() reopen: %v", err)
	}
	if _, ok, _ := cp2.Memory().Get(ctx, "sleep.model"); !ok {
		t.Errorf("write did not persist across handles")
	}

	hits, err := cp.Memory().Search(ctx, "precedence")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 || hits[0].Key != "sleep.model" {
		t.Errorf("Search(precedence) = %+v, want the one entry", hits)
	}

	if err := mem.Put(ctx, Entry{Value: "no key"}); err == nil {
		t.Errorf("Put with empty key must error")
	}
}

// The local adapter has a brain but no fleet: fleet verbs return ErrNoFleet so the
// command can hint "link ostra" instead of pretending there are tasks.
func TestLocalFleetIsEmptyButHonest(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cp, err := Local()
	if err != nil {
		t.Fatalf("Local(): %v", err)
	}
	ctx := context.Background()
	f := cp.Fleet()
	if _, err := f.List(ctx); !errors.Is(err, ErrNoFleet) {
		t.Errorf("List err = %v, want ErrNoFleet", err)
	}
	if _, err := f.Watch(ctx); !errors.Is(err, ErrNoFleet) {
		t.Errorf("Watch err = %v, want ErrNoFleet", err)
	}
	if err := f.Steer(ctx, "t1", "msg"); !errors.Is(err, ErrNoFleet) {
		t.Errorf("Steer err = %v, want ErrNoFleet", err)
	}
}

// Select routes the FRENS_LINK backend.
func TestSelectBackend(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	cp, err := Select(Config{Backend: "local"})
	if err != nil {
		t.Fatalf("Select(local): %v", err)
	}
	if cp.Name() != LocalName {
		t.Errorf("Select(local) = %q, want local", cp.Name())
	}

	if _, err := Select(Config{Backend: "bogus"}); err == nil {
		t.Errorf("Select(bogus) must error")
	}
}
