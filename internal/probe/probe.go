package probe

import (
	"context"
	"fmt"

	"netwatch/internal/domain"
)

// Probe runs one check. Caller owns deadline via ctx.
type Probe interface {
	Type() domain.CheckType
	Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error)
}

// Registry maps check types to implementations.
type Registry struct {
	byType map[domain.CheckType]Probe
}

func NewRegistry(probes ...Probe) *Registry {
	r := &Registry{byType: make(map[domain.CheckType]Probe)}
	for _, p := range probes {
		r.byType[p.Type()] = p
	}
	return r
}

func (r *Registry) Get(t domain.CheckType) (Probe, error) {
	p, ok := r.byType[t]
	if !ok {
		return nil, fmt.Errorf("unsupported check type %q", t)
	}
	return p, nil
}

func (r *Registry) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	p, err := r.Get(spec.Type)
	if err != nil {
		return domain.Observation{}, err
	}
	return p.Check(ctx, spec)
}
