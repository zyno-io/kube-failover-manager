package workerautoscaler

import (
	"context"
	"net/netip"
)

type Instance struct {
	ID      string
	Address netip.Addr
	Active  bool
}

type Provider interface {
	// Create is called at most once for a persisted machine request.
	Create(context.Context, Pool, Machine) (string, error)
	// Lookup must verify provider ownership and return nil only on confirmed absence.
	Lookup(context.Context, Pool, Machine) (*Instance, error)
	BootMediaAttached(context.Context, Pool, Machine) (bool, error)
	DetachBootMedia(context.Context, Machine) error
	VolumesAttached(context.Context, Machine) (bool, error)
	Delete(context.Context, Machine) error
}

type Enrollment interface {
	// Apply verifies instance and endpoint binding before delivering a worker config.
	Apply(context.Context, Pool, Machine, Instance) error
}
