package link

import (
	"context"
	"errors"
)

// NoneName is the Name reported by the null control plane.
const NoneName = "none"

// ErrNotLinked is returned by the null adapter for every operation. Callers use
// errors.Is(err, ErrNotLinked) to show a "no control plane linked" hint instead of
// treating a standalone frens as a failure.
var ErrNotLinked = errors.New("no control plane linked")

// Null returns the default binding: a control plane that links nothing. Every
// operation returns ErrNotLinked, so a standalone frens behaves exactly as before.
func Null() ControlPlane { return nullPlane{} }

type nullPlane struct{}

func (nullPlane) Name() string        { return NoneName }
func (nullPlane) Fleet() FleetBus     { return nullFleet{} }
func (nullPlane) Memory() MemoryStore { return nullMemory{} }

type nullFleet struct{}

func (nullFleet) Watch(context.Context) (<-chan TaskEvent, error)  { return nil, ErrNotLinked }
func (nullFleet) List(context.Context) ([]Task, error)             { return nil, ErrNotLinked }
func (nullFleet) Steer(context.Context, string, string) error      { return ErrNotLinked }
func (nullFleet) Takeover(context.Context, string, Identity) error { return ErrNotLinked }

type nullMemory struct{}

func (nullMemory) Get(context.Context, string) (Entry, bool, error) {
	return Entry{}, false, ErrNotLinked
}
func (nullMemory) Search(context.Context, string) ([]Entry, error) { return nil, ErrNotLinked }
func (nullMemory) Put(context.Context, Entry) error                { return ErrNotLinked }
