// Package actuator performs the region switch on Kubernetes: repoint the
// connection-string ConfigMap to the secondary cluster and roll the dependent
// Deployments so their pods re-bootstrap. Failover only; failback is manual.
package actuator

import "context"

// Annotation names stamped on a rolled Deployment. AnnSwitchedTo is deterministic
// (the secondary connstring), so a retry can tell an already-rolled Deployment from
// one still to roll. AnnRestartedAt is informational.
const (
	AnnSwitchedTo  = "observer/switched-to"
	AnnRestartedAt = "observer/restartedAt"
)

type Config struct {
	ConfigMaps  []Ref // connstring ConfigMaps to patch, each with its own namespace
	ConfigKey   string
	Deployments []Ref  // Deployments to roll, each with its own namespace
	Secondary   string // connection string to switch to
	DryRun      bool
}

// Target is one object a switch must move, and whether it is on the secondary.
type Target struct {
	Kind      string // "ConfigMap" or "Deployment"
	Ref       Ref
	Converged bool
}

// Result is what one Switch call did. Switched is false when it was a no-op
// (already on secondary) so the caller can log idempotent skips, and when a target
// failed. Patched and Targets then still tell how much of the estate moved.
type Result struct {
	Switched bool
	Patched  int      // ConfigMaps this call moved to the secondary
	Targets  []Target // nil in a dry run
}

// Actuator performs a region switch.
type Actuator interface {
	Switch(ctx context.Context) (Result, error)
}

// Mock records the call for tests.
type Mock struct {
	Called   bool
	Switched bool
	Patched  int
	Targets  []Target
	Err      error
}

func (m *Mock) Switch(context.Context) (Result, error) {
	m.Called = true
	return Result{Switched: m.Switched, Patched: m.Patched, Targets: m.Targets}, m.Err
}
