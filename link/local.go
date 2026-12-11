package link

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrNoFleet is returned by a control plane that has a shared brain but no fleet of
// in-flight agents (the local adapter). Fleet verbs report it as a hint to link a
// real control plane rather than as a failure.
var ErrNoFleet = errors.New("this control plane has no fleet; link ostra for in-flight agents")

// LocalName is the Name reported by the local reference adapter.
const LocalName = "local"

// Local returns the local reference control plane: a real, file-backed shared-memory
// store under ~/.frens/link-local, and no fleet. It makes the shared-memory seam work
// today, with no server, and is the reference MemoryStore the ostra adapter mirrors.
// Selected with FRENS_LINK=local.
func Local() (ControlPlane, error) {
	dir, err := localDir()
	if err != nil {
		return nil, err
	}
	m, err := newLocalMemory(filepath.Join(dir, "memory.json"))
	if err != nil {
		return nil, err
	}
	return localPlane{mem: m}, nil
}

func localDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	// Shares the ~/.frens root with the rest of frens, but under its own subtree so
	// it never collides with a run's state.
	dir := filepath.Join(home, ".frens", "link-local")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

type localPlane struct{ mem *localMemory }

func (localPlane) Name() string          { return LocalName }
func (localPlane) Fleet() FleetBus       { return localFleet{} }
func (p localPlane) Memory() MemoryStore { return p.mem }

// localFleet has no in-flight agents: the local adapter is a shared brain only.
type localFleet struct{}

func (localFleet) Watch(context.Context) (<-chan TaskEvent, error)  { return nil, ErrNoFleet }
func (localFleet) List(context.Context) ([]Task, error)             { return nil, ErrNoFleet }
func (localFleet) Steer(context.Context, string, string) error      { return ErrNoFleet }
func (localFleet) Takeover(context.Context, string, Identity) error { return ErrNoFleet }

// localMemory is a file-backed shared brain: one entry per key, every write carrying
// provenance, persisted atomically so a crash mid-write cannot corrupt the store.
type localMemory struct {
	path string
	mu   sync.Mutex
}

func newLocalMemory(path string) (*localMemory, error) {
	m := &localMemory{path: path}
	// Touch-load once to surface a corrupt store early rather than on first write.
	if _, err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *localMemory) load() (map[string]Entry, error) {
	b, err := os.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Entry{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]Entry{}
	if len(b) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (m *localMemory) save(data map[string]Entry) error {
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

func (m *localMemory) Get(_ context.Context, key string) (Entry, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := m.load()
	if err != nil {
		return Entry{}, false, err
	}
	e, ok := data[key]
	return e, ok, nil
}

func (m *localMemory) Search(_ context.Context, query string) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := m.load()
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var out []Entry
	for _, e := range data {
		if q == "" ||
			strings.Contains(strings.ToLower(e.Key), q) ||
			strings.Contains(strings.ToLower(e.Value), q) ||
			strings.Contains(strings.ToLower(e.Provenance), q) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (m *localMemory) Put(_ context.Context, e Entry) error {
	if e.Key == "" {
		return errors.New("memory entry needs a key")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := m.load()
	if err != nil {
		return err
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	if e.Origin == "" {
		e.Origin = "frens"
	}
	data[e.Key] = e
	return m.save(data)
}
