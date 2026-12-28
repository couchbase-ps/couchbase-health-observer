package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/couchbaselabs/couchbase-health-observer/pkg/actuator"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/metrics"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/notify"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/obslog"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/probes"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/state"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/svchealth"
)

// clusterRef is one cluster the observer knows: its fixed role, how the logs and
// metrics name it, and how to check it.
type clusterRef struct {
	Role   string // "primary" (--conn) or "secondary" (--secondary-conn)
	Disp   string // role + addresses, for the switch narrative
	Region string // metric label
	Conn   string
	Prober svchealth.Prober // nil when the cluster cannot be checked
}

// loop is the poll loop. tick runs one cycle and is only called from one goroutine.
type loop struct {
	acts               Actuators
	critical           []string
	primary, secondary clusterRef
	active             *svchealth.ActiveProber // shared with the HTTP handler
	machine            *state.Machine
	deps               switchDeps
	cmRefs, depRefs    []actuator.Ref
	failoverDelay      time.Duration
	dryRun             bool
	reload             *reloader // applies rotated credential files
	hb                 *probes.Heartbeat
	firstEval          *atomic.Bool // set true after the first health evaluation completes
	log                *slog.Logger
	now                func() time.Time

	causes      causeLog
	onSecondary bool                // the secondary is the active cluster
	moved       bool                // a switch moved at least one ConfigMap, maybe not all
	lastStatus  string              // empty forces INFO on the first tick
	lastHosts   map[string]struct{} // nil until the first round is seen
}

// current is the cluster the applications use, as far as this observer knows.
func (l *loop) current() clusterRef {
	if l.onSecondary {
		return l.secondary
	}
	return l.primary
}

// seed sets the switch metrics from what the ConfigMaps said at startup. stale lists
// the ones that are not on the secondary. When only some are, an earlier instance
// stopped in the middle of a switch and counted it already.
func (l *loop) seed(alreadySwitched bool, stale []actuator.Ref) {
	l.moved = alreadySwitched || (len(stale) > 0 && len(stale) < len(l.cmRefs))
	if !l.moved {
		metrics.ActiveRegion.WithLabelValues(l.primary.Region).Set(1)
		return
	}
	l.setActiveSecondary()
	targets := make([]actuator.Target, 0, len(l.cmRefs))
	for _, ref := range l.cmRefs {
		targets = append(targets, actuator.Target{Kind: "ConfigMap", Ref: ref, Converged: !slices.Contains(stale, ref)})
	}
	setTargets(targets)
}

func (l *loop) setActiveSecondary() {
	metrics.ActiveRegion.WithLabelValues(l.primary.Region).Set(0)
	metrics.ActiveRegion.WithLabelValues(l.secondary.Region).Set(1)
}

// followSecondary moves EVERYTHING that names or reads a cluster in one go:
// the role label, the display name, the couchbase_up label, the probe target
// and the cluster-map baseline. Keeping it in one place is the point: a label
// that moved without its prober is exactly the bug this fixes. The baseline
// must be dropped too, or the next tick diffs the secondary's hosts against
// the primary's and reports every primary node as having left the secondary.
func (l *loop) followSecondary() {
	l.onSecondary = true
	l.active.Set(l.secondary.Prober)
	l.lastHosts = nil
	// Nobody checks the primary or the readiness of a secondary any more, so a series
	// left behind would keep its last value forever and alert about it.
	metrics.CouchbaseUp.DeleteLabelValues(l.primary.Region)
	metrics.SetConnectionError(l.primary.Role, "")
	metrics.SecondaryUp.DeleteLabelValues()
	l.log.Info("probe_target", "target", l.secondary.Disp)
}

func (l *loop) tick(ctx context.Context) {
	l.hb.Tick()
	l.reload.run()
	cluster := l.current()
	secondary := l.checkSecondary(ctx) // runs at the same time as the check below
	rep, probeSet := svchealth.Evaluate(ctx, l.active, l.critical, l.now().UTC().Format(time.RFC3339))
	l.reportCause(cluster, rep)
	secStatus := l.reportSecondary(<-secondary)
	l.firstEval.Store(true)
	metrics.LoopLastTick.Set(float64(l.now().Unix()))

	// DEGRADED counts as up: the critical path is healthy (mirrors /health/couchbase 200).
	// UNKNOWN has no series: 0 or 1 would both claim something nobody measured.
	switch rep.Status {
	case svchealth.StatusUnknown:
		metrics.CouchbaseUp.DeleteLabelValues(cluster.Region)
	case "DOWN":
		metrics.CouchbaseUp.WithLabelValues(cluster.Region).Set(0)
	default:
		metrics.CouchbaseUp.WithLabelValues(cluster.Region).Set(1)
	}
	for svc, sh := range rep.Services {
		s := 0.0
		if sh.Status == "UP" {
			s = 1.0
		}
		metrics.ServiceUp.WithLabelValues(svc).Set(s)
	}
	res := l.machine.Observe(rep.Status)
	down := l.machine.DownSeconds(l.now())
	metrics.SustainedDownSeconds.Set(down)

	// DEBUG: one summary line per tick. TRACE: the full per-node breakdown
	// (which node, which service): the per-endpoint detail lives here, no
	// separate line-per-ping.
	nodes := svchealth.ByNode(probeSet)
	healthy, total := svchealth.NodeSummary(nodes)
	l.log.Debug("cluster_detail", "listening", cluster.Role, "primary_conn", l.primary.Conn,
		"secondary_conn", l.secondary.Conn, "nodes", fmt.Sprintf("%d/%d", healthy, total))
	l.log.Log(ctx, obslog.LevelTrace, "cluster_nodes", "region", cluster.Role, "nodes", svchealth.RenderNodes(nodes))

	cur := svchealth.HostSet(probeSet)
	l.logClusterMap(cluster.Role, cur)

	// Countdown start: first DOWN of a new window, not yet switched.
	changed := rep.Status != l.lastStatus
	if rep.Status == "DOWN" && changed && l.acts.Any() && !l.machine.Switched() {
		l.log.Info("failover_countdown_start", "delay", l.failoverDelay, "secondary", l.secondary.Disp, "active_region", cluster.Disp)
	}

	// Health line: INFO on change, DEBUG steady. Carries switched + active_region.
	l.log.Log(ctx, healthLevel(changed), "health",
		"status", rep.Status, "reason", rep.Reason, "cause", string(rep.Cause), "switch_required", res.SwitchRequired,
		"switched", l.machine.Switched(), "observe_only", !l.acts.Any(), "active_region", cluster.Role,
		"sustained_down_s", down)
	l.lastStatus = rep.Status

	if res.SwitchRequired && l.acts.Any() {
		l.trySwitch(ctx, rep, secStatus, sortedHosts(cur))
	}
}

// checkSecondary checks the switch target in the background, so a problem there is
// known before an outage. The channel gives nil when there is no target: observe
// only, no --secondary-conn, or the secondary is already the active cluster.
func (l *loop) checkSecondary(ctx context.Context) <-chan *svchealth.Report {
	ch := make(chan *svchealth.Report, 1)
	switch {
	case !l.acts.Any() || l.secondary.Conn == "" || l.onSecondary:
		ch <- nil
	case l.secondary.Prober == nil:
		ch <- &svchealth.Report{Status: "DOWN"}
	default:
		checkedAt := l.now().UTC().Format(time.RFC3339)
		go func() {
			rep, _ := svchealth.Evaluate(ctx, l.secondary.Prober, l.critical, checkedAt)
			ch <- &rep
		}()
	}
	return ch
}

// reportSecondary puts the secondary check in the metrics and the log, and returns
// its status ("" when there was no check).
func (l *loop) reportSecondary(rep *svchealth.Report) string {
	if rep == nil {
		return ""
	}
	l.reportCause(l.secondary, *rep)
	up := 0.0
	if secondaryReady(rep.Status) {
		up = 1.0
	}
	metrics.SecondaryUp.WithLabelValues().Set(up)
	return rep.Status
}

// reportCause puts the connection cause of a cluster in the metric and the log.
func (l *loop) reportCause(c clusterRef, rep svchealth.Report) {
	metrics.SetConnectionError(c.Role, string(rep.Cause))
	if !l.causes.due(c.Role, rep.Cause, l.now()) {
		return
	}
	if rep.Cause == svchealth.CauseNone {
		l.log.Info("connection_recovered", "cluster", c.Disp)
		return
	}
	l.log.Log(context.Background(), causeLevel(rep.Cause), "connection_error",
		"cluster", c.Disp, "cause", string(rep.Cause), "host", rep.CauseHost, "detail", rep.CauseDetail)
}

// logClusterMap reports the cluster-map delta (INFO added / WARN removed / INFO
// new map on change).
func (l *loop) logClusterMap(role string, cur map[string]struct{}) {
	if l.lastHosts == nil {
		l.log.Info("cluster_map", "nodes", sortedHosts(cur))
	} else {
		added, removed := svchealth.DiffHosts(l.lastHosts, cur)
		for _, h := range removed {
			l.log.Warn("cluster_map_change", "action", "removed", "host", h, "cluster", role)
		}
		for _, h := range added {
			l.log.Info("cluster_map_change", "action", "added", "host", h, "cluster", role)
		}
		if len(added)+len(removed) > 0 {
			l.log.Info("cluster_map", "nodes", sortedHosts(cur))
		}
	}
	l.lastHosts = cur
}

// trySwitch performs the due switch, unless the secondary cannot take it.
func (l *loop) trySwitch(ctx context.Context, rep svchealth.Report, secStatus, primaryNodes string) {
	if l.secondary.Conn == "" {
		l.log.Warn("switch_skipped", "reason", "secondary_conn_empty")
		return
	}
	if !secondaryReady(secStatus) {
		l.log.Warn("switch_held", "reason", "secondary_not_ready", "secondary_status", secStatus)
		return
	}
	l.log.Info("switch_required", "active_region", l.primary.Disp, "secondary", l.secondary.Disp)
	ev := newSwitchEvent(l.acts, rep.Reason, l.machine.DownSeconds(l.now()),
		notify.Endpoint{Role: "primary", Conn: l.primary.Conn, Label: l.primary.Region, Nodes: strings.Fields(primaryNodes)},
		notify.Endpoint{Role: "secondary", Conn: l.secondary.Conn, Label: l.secondary.Region, Status: secStatus},
		l.cmRefs, l.depRefs, l.dryRun)
	info := switchInfo{FromDisp: l.primary.Disp, ToDisp: l.secondary.Disp, SecondaryConn: l.secondary.Conn, PrimaryNodes: primaryNodes}
	// runSwitch's bool follows whichever path can actually move the
	// applications (k8s alone when enabled, else the webhook), so one
	// gate covers the state machine latch and the probe target.
	out := runSwitch(ctx, l.deps, info, ev)
	// The first ConfigMap that moves IS the failover for its apps, so report it even
	// when another target is stuck. The retries belong to the same switch.
	if out.Moved && !l.moved {
		l.moved = true
		metrics.FailoverTotal.Inc()
	}
	if out.Moved || out.Latch {
		l.setActiveSecondary()
	}
	if !out.Latch {
		return
	}
	l.machine.MarkSwitched()
	if l.dryRun {
		// A dry run patched nothing, so the apps still read the primary.
		// Health must describe the cluster they use, not the one this
		// tick only pretended to move to.
		l.log.Info("probe_target_held", "reason", "dry_run", "using", l.primary.Disp)
		return
	}
	l.followSecondary()
}
