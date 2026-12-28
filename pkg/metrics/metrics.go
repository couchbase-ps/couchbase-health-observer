// Package metrics is the observer's self-observability surface: series about the
// observer and its verdicts (not just the database), served at /metrics for
// Prometheus. Uses a dedicated registry so tests are deterministic.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var reg = prometheus.NewRegistry()

func gauge(name, help string) prometheus.Gauge {
	g := prometheus.NewGauge(prometheus.GaugeOpts{Name: name, Help: help})
	reg.MustRegister(g)
	return g
}

func gaugeVec(name, help string, labels ...string) *prometheus.GaugeVec {
	g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, labels)
	reg.MustRegister(g)
	return g
}

func counter(name, help string) prometheus.Counter {
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: name, Help: help})
	reg.MustRegister(c)
	return c
}

func counterVec(name, help string, labels ...string) *prometheus.CounterVec {
	c := prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	reg.MustRegister(c)
	return c
}

var (
	LoopLastTick = gauge("observer_loop_last_tick_timestamp_seconds",
		"Unix time of the last active-loop iteration (heartbeat age source).")
	CouchbaseUp = gaugeVec("observer_couchbase_up",
		"Current DB verdict per region (1=UP, 0=DOWN).", "region")
	ConnectionError = gaugeVec("observer_connection_error",
		"Why a cluster is not reachable (1 on the current cause, no series when it is).", "cluster", "cause")
	ServiceUp = gaugeVec("observer_service_up",
		"Per-service ping result (1=reachable, 0=not).", "service")
	SustainedDownSeconds = gauge("observer_sustained_down_seconds",
		"How long the current primary outage has persisted (0 when healthy).")
	ActiveRegion = gaugeVec("observer_active_region",
		"Region the app ConfigMaps point to (value 1 on the active label). Changes when the first ConfigMap moves.", "region")
	FailoverTotal = counter("observer_failover_total",
		"Total region switches, counted once when the first ConfigMap moves.")
	FailoverErrors = counter("observer_failover_errors_total",
		"Total actuation errors.")
	LastActuationSuccess = gauge("observer_last_actuation_success_timestamp_seconds",
		"Unix time of the last successful actuation.")
	SecondaryUp = gaugeVec("observer_secondary_up",
		"Secondary region readiness at last check (1=ready, 0=not; switch is held when 0). No series without a secondary to check.")
	TargetConverged = gaugeVec("observer_target_converged",
		"Per switch target, whether it is on the secondary (1) or still behind (0). No series before a switch starts.", "kind", "target_namespace", "target_name")
	WebhookTotal = counterVec("observer_webhook_total",
		"Webhook deliveries by outcome (ok = 2xx, error = exhausted retries).", "result")
	WebhookLastSuccess = gauge("observer_webhook_last_success_timestamp_seconds",
		"Unix time of the last successful webhook delivery.")
)

// SetConnectionError keeps at most one cause per cluster. An empty cause removes it.
func SetConnectionError(cluster, cause string) {
	ConnectionError.DeletePartialMatch(prometheus.Labels{"cluster": cluster})
	if cause != "" {
		ConnectionError.WithLabelValues(cluster, cause).Set(1)
	}
}

// Handler serves the observer's metrics registry.
func Handler() http.Handler {
	return promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
}
