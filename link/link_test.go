package link

import (
	"context"
	"errors"
	"testing"
)

// The null adapter must return ErrNotLinked for every operation, so a standalone
// frens degrades cleanly instead of erroring in some surprising way.
func TestNullAdapterNotLinked(t *testing.T) {
	cp := Null()
	if Linked(cp) {
		t.Fatalf("Null() must not report as linked")
	}
	if cp.Name() != NoneName {
		t.Fatalf("Null().Name() = %q, want %q", cp.Name(), NoneName)
	}

	ctx := context.Background()
	f := cp.Fleet()
	if _, err := f.Watch(ctx); !errors.Is(err, ErrNotLinked) {
		t.Errorf("Watch err = %v, want ErrNotLinked", err)
	}
	if _, err := f.List(ctx); !errors.Is(err, ErrNotLinked) {
		t.Errorf("List err = %v, want ErrNotLinked", err)
	}
	if err := f.Steer(ctx, "t1", "nudge"); !errors.Is(err, ErrNotLinked) {
		t.Errorf("Steer err = %v, want ErrNotLinked", err)
	}
	if err := f.Takeover(ctx, "t1", Identity{Tool: "frens", Role: "lead"}); !errors.Is(err, ErrNotLinked) {
		t.Errorf("Takeover err = %v, want ErrNotLinked", err)
	}

	m := cp.Memory()
	if _, ok, err := m.Get(ctx, "k"); ok || !errors.Is(err, ErrNotLinked) {
		t.Errorf("Get ok=%v err=%v, want false + ErrNotLinked", ok, err)
	}
	if _, err := m.Search(ctx, "q"); !errors.Is(err, ErrNotLinked) {
		t.Errorf("Search err = %v, want ErrNotLinked", err)
	}
	if err := m.Put(ctx, Entry{Key: "k", Value: "v", Origin: "frens"}); !errors.Is(err, ErrNotLinked) {
		t.Errorf("Put err = %v, want ErrNotLinked", err)
	}
}

// Select must bind null when unconfigured and refuse honestly when configured but
// not yet wired. This is the one seam M1 changes; locking it down now keeps the
// caller contract stable.
func TestSelectBinding(t *testing.T) {
	cp, err := Select(Config{})
	if err != nil {
		t.Fatalf("Select(empty) err = %v, want nil", err)
	}
	if Linked(cp) {
		t.Errorf("Select(empty) must return the null binding")
	}

	cp, err = Select(Config{CoreURL: "http://localhost:8787"})
	if !errors.Is(err, ErrAdapterNotWired) {
		t.Errorf("Select(configured) err = %v, want ErrAdapterNotWired", err)
	}
	if cp != nil {
		t.Errorf("Select(configured) must return nil plane with its error, got %v", cp)
	}
}

// FromEnv reads the documented variables.
func TestFromEnv(t *testing.T) {
	t.Setenv(EnvCoreURL, "http://core.example:8787")
	t.Setenv(EnvToken, "secret-token-value")
	c := FromEnv()
	if c.CoreURL != "http://core.example:8787" {
		t.Errorf("CoreURL = %q", c.CoreURL)
	}
	if c.Token != "secret-token-value" {
		t.Errorf("Token not read from %s", EnvToken)
	}
}
