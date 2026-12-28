package main

import (
	"fmt"
	"strings"
)

// Actuators is the set of actions the observer performs on a switch decision.
// The zero value performs none, which is observe-only mode: the poll
// loop reports metrics and logs and never switches. Because the flag value IS the set, "active
// but nothing configured" cannot be expressed.
type Actuators struct {
	K8s     bool // patch the connstring ConfigMap and roll the dependent Deployments
	Webhook bool // POST the switch request to an external endpoint
}

// Any reports whether at least one actuator is enabled (i.e. a switch is possible).
func (a Actuators) Any() bool { return a.K8s || a.Webhook }

// List renders the enabled actuators in a stable order, for logs and payloads.
func (a Actuators) List() []string {
	var out []string
	if a.K8s {
		out = append(out, "k8s")
	}
	if a.Webhook {
		out = append(out, "webhook")
	}
	return out
}

// parseActuators turns --actuators into the set. An empty list is observe only.
func parseActuators(list string) (Actuators, error) {
	var a Actuators
	for _, part := range strings.Split(list, ",") {
		switch strings.TrimSpace(part) {
		case "":
			continue
		case "k8s":
			a.K8s = true
		case "webhook":
			a.Webhook = true
		default:
			return Actuators{}, fmt.Errorf("unknown actuator %q in --actuators (want k8s and/or webhook)", strings.TrimSpace(part))
		}
	}
	return a, nil
}
