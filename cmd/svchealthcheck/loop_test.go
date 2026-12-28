package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/couchbaselabs/couchbase-health-observer/pkg/actuator"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/metrics"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/obslog"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/probes"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/state"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/svchealth"
	"github.com/prometheus/client_golang/prometheus"
)

// fakeProber is a cluster whose health a test changes between ticks.
type fakeProber struct {
	up    atomic.Bool
	calls atomic.Int32
	diag  svchealth.Diagnosis // what Diagnose reports while up is false
	delay time.Duration       // how long one Probe takes
}

func (f *fakeProber) Diagnose(context.Context, []string) svchealth.Diagnosis { return f.diag }

func newFake(up bool) *fakeProber {
	f := &fakeProber{}
	f.up.Store(up)
	return f
}

func (f *fakeProber) Probe(context.Context) ([]svchealth.Probe, error) {
	f.calls.Add(1)
	time.Sleep(f.delay)
	return []svchealth.Probe{{Service: "kv", Host: "10.0.0.1", OK: f.up.Load()}}, nil
}

// loopFixture is a loop on a fake clock, with its log captured.
type loopFixture struct {
	*loop
	clock              time.Time
	log                bytes.Buffer
	primary, secondary *fakeProber
	act                *actuator.Mock
}

func newLoopFixture(t *testing.T) *loopFixture {
	t.Helper()
	for _, v := range []*prometheus.GaugeVec{metrics.CouchbaseUp, metrics.ServiceUp, metrics.ActiveRegion, metrics.ConnectionError, metrics.SecondaryUp, metrics.TargetConverged} {
		v.Reset()
	}
	f := &loopFixture{
		clock:     time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		primary:   newFake(true),
		secondary: newFake(true),
		act:       &actuator.Mock{Switched: true},
	}
	now := func() time.Time { return f.clock }
	log := obslog.NewHuman(&f.log, obslog.LevelTrace)
	f.loop = &loop{
		acts:          Actuators{K8s: true},
		critical:      []string{"kv"},
		primary:       clusterRef{Role: "primary", Disp: "primary (10.0.0.1)", Region: "region-a", Conn: "couchbase://10.0.0.1", Prober: f.primary},
		secondary:     clusterRef{Role: "secondary", Disp: "secondary (10.1.0.1)", Region: "region-b", Conn: "couchbase://10.1.0.1", Prober: f.secondary},
		active:        svchealth.NewActiveProber(f.primary),
		machine:       state.New(state.Config{FailoverDelay: 30 * time.Second, Now: now}),
		deps:          switchDeps{Act: f.act, Log: log},
		failoverDelay: 30 * time.Second,
		reload:        &reloader{log: log, now: now},
		hb:            &probes.Heartbeat{},
		firstEval:     &atomic.Bool{},
		log:           log,
		now:           now,
	}
	return f
}

// tickAt runs one cycle at the given second of the scenario.
func (f *loopFixture) tickAt(sec int) {
	f.clock = time.Date(2026, 1, 1, 0, 0, sec, 0, time.UTC)
	f.tick(context.Background())
}

// series returns the /metrics lines that start with prefix.
func series(prefix string) []string {
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	var out []string
	for _, l := range strings.Split(rec.Body.String(), "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

func wantSeries(t *testing.T, prefix string, want ...string) {
	t.Helper()
	got := series(prefix)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("series %s = %v, want %v", prefix, got, want)
	}
}

func TestLoopSwitchesAfterDelay(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	f.tickAt(0)
	f.tickAt(25)
	if f.act.Called {
		t.Fatal("switched before the failover delay")
	}
	wantSeries(t, "observer_couchbase_up", `observer_couchbase_up{region="region-a"} 0`)
	f.tickAt(30)
	if !f.act.Called || !f.machine.Switched() {
		t.Fatal("did not switch after the failover delay")
	}
	// Health, labels and logs all follow the secondary from the next tick on.
	f.tickAt(35)
	wantSeries(t, "observer_couchbase_up", `observer_couchbase_up{region="region-b"} 1`)
	if !strings.Contains(f.log.String(), "secondary UP") {
		t.Errorf("health does not follow the secondary:\n%s", f.log.String())
	}
}

func TestLoopHoldsSwitchWhenSecondaryDown(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	f.secondary.up.Store(false)
	f.tickAt(0)
	f.tickAt(30)
	if f.act.Called {
		t.Fatal("switched into a DOWN secondary")
	}
	if !strings.Contains(f.log.String(), "Switch held") {
		t.Errorf("no switch_held line:\n%s", f.log.String())
	}
}

func TestLoopDryRunKeepsPrimary(t *testing.T) {
	f := newLoopFixture(t)
	f.dryRun = true
	f.primary.up.Store(false)
	f.tickAt(0)
	f.tickAt(30)
	f.tickAt(35)
	wantSeries(t, "observer_couchbase_up", `observer_couchbase_up{region="region-a"} 0`)
}

func TestLoopAdoptsSwitchedState(t *testing.T) {
	f := newLoopFixture(t)
	f.machine = state.New(state.Config{FailoverDelay: 30 * time.Second, AlreadySwitched: true, Now: f.now})
	f.primary.up.Store(false)
	f.followSecondary()
	f.tickAt(0)
	wantSeries(t, "observer_couchbase_up", `observer_couchbase_up{region="region-b"} 1`)
}

func TestLoopReportsCause(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	f.primary.diag = svchealth.Diagnosis{Cause: svchealth.CauseRefused, Host: "10.0.0.1:11210", Detail: "connection refused"}
	f.tickAt(0)
	f.tickAt(5)
	line := "WARN  cluster   Cannot use primary (10.0.0.1): refused on 10.0.0.1:11210: connection refused"
	if n := strings.Count(f.log.String(), line); n != 1 {
		t.Errorf("%d lines %q, want 1:\n%s", n, line, f.log.String())
	}
	wantSeries(t, "observer_connection_error", `observer_connection_error{cause="refused",cluster="primary"} 1`)

	f.primary.diag = svchealth.Diagnosis{Cause: svchealth.CauseBucket, Detail: "EACCESS: no access"}
	f.tickAt(10)
	if !strings.Contains(f.log.String(), "ERROR cluster   Cannot use primary (10.0.0.1): bucket: EACCESS: no access") {
		t.Errorf("no ERROR line for the bucket cause:\n%s", f.log.String())
	}
	wantSeries(t, "observer_connection_error", `observer_connection_error{cause="bucket",cluster="primary"} 1`)

	f.primary.up.Store(true)
	f.tickAt(15)
	if !strings.Contains(f.log.String(), "primary (10.0.0.1) is reachable again") {
		t.Errorf("no recovery line:\n%s", f.log.String())
	}
	wantSeries(t, "observer_connection_error")
}

// Covers a rotation where the user and the password file change at different
// moments: the logins fail for a while, then work again.
func TestLoopRejectedPrimaryNeverSwitches(t *testing.T) {
	for _, cause := range []svchealth.Cause{svchealth.CauseTLS, svchealth.CauseAuth} {
		t.Run(string(cause), func(t *testing.T) {
			f := newLoopFixture(t)
			f.primary.up.Store(false)
			f.primary.diag = svchealth.Diagnosis{Cause: cause, Detail: "rejected"}
			for i := range 100 {
				f.tickAt(i * 5)
			}
			if f.act.Called || f.machine.Switched() {
				t.Fatal("switched because of the observer's own problem")
			}
			f.primary.up.Store(true)
			f.tickAt(500)
			wantSeries(t, "observer_sustained_down_seconds", "observer_sustained_down_seconds 0")
		})
	}
}

func TestLoopUnknownSecondaryHoldsSwitch(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	f.secondary.up.Store(false)
	f.secondary.diag = svchealth.Diagnosis{Cause: svchealth.CauseTLS, Detail: "rejected"}
	f.tickAt(0)
	f.tickAt(30)
	if f.act.Called {
		t.Fatal("switched into a secondary that rejects the observer")
	}
	if !strings.Contains(f.log.String(), "Switch held - secondary not ready (UNKNOWN)") {
		t.Errorf("no switch_held line:\n%s", f.log.String())
	}
}

func TestLoopUnknownDropsCouchbaseUp(t *testing.T) {
	f := newLoopFixture(t)
	f.tickAt(0)
	f.primary.up.Store(false)
	f.primary.diag = svchealth.Diagnosis{Cause: svchealth.CauseAuth, Detail: "rejected"}
	f.tickAt(5)
	wantSeries(t, "observer_couchbase_up")
	if !strings.Contains(f.log.String(), "primary UNKNOWN - the cluster rejects the observer (auth); no switch while this lasts") {
		t.Errorf("no UNKNOWN health line:\n%s", f.log.String())
	}
	f.primary.up.Store(true)
	f.tickAt(10)
	wantSeries(t, "observer_couchbase_up", `observer_couchbase_up{region="region-a"} 1`)
}

// The login fails between short outages, as in a rolling restart after a rotation.
func TestLoopRejectionBetweenOutagesNeverSwitches(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	for i := range 60 {
		f.primary.diag = svchealth.Diagnosis{Cause: svchealth.CauseRefused, Detail: "refused"}
		if i%6 == 5 {
			f.primary.diag = svchealth.Diagnosis{Cause: svchealth.CauseAuth, Detail: "rejected"}
		}
		f.tickAt(i * 5)
	}
	if f.act.Called {
		t.Fatal("separate outages of 25 s added up to a switch")
	}
}

func TestLoopObserveOnly(t *testing.T) {
	f := newLoopFixture(t)
	f.acts = Actuators{}
	f.primary.up.Store(false)
	for i := range 721 {
		f.tickAt(i * 5)
	}
	wantSeries(t, "observer_couchbase_up", `observer_couchbase_up{region="region-a"} 0`)
	wantSeries(t, "observer_loop_last_tick_timestamp_seconds", "observer_loop_last_tick_timestamp_seconds 1.7672292e+09")
	if f.act.Called {
		t.Error("observe-only called an actuator")
	}
	log := f.log.String()
	for _, event := range []string{"Countdown", "Switch required", "Switch held"} {
		if strings.Contains(log, event) {
			t.Errorf("observe-only logged %q:\n%s", event, log)
		}
	}
	if !strings.Contains(log, "(active; observe only)") {
		t.Errorf("the DOWN line does not say observe only:\n%s", log)
	}
}

func TestLoopChecksSecondaryEveryTick(t *testing.T) {
	f := newLoopFixture(t)
	f.secondary.up.Store(false)
	f.secondary.diag = svchealth.Diagnosis{Cause: svchealth.CauseRefused, Host: "10.1.0.1:11210", Detail: "connection refused"}
	f.tickAt(0)
	wantSeries(t, "observer_secondary_up", "observer_secondary_up 0")
	wantSeries(t, "observer_connection_error", `observer_connection_error{cause="refused",cluster="secondary"} 1`)
	if !strings.Contains(f.log.String(), "Cannot use secondary (10.1.0.1): refused") {
		t.Errorf("the secondary cause is not logged:\n%s", f.log.String())
	}
	f.secondary.up.Store(true)
	f.tickAt(5)
	wantSeries(t, "observer_secondary_up", "observer_secondary_up 1")
	wantSeries(t, "observer_connection_error")
}

func TestLoopSwitchTickChecksSecondaryOnce(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	f.tickAt(0)
	f.tickAt(30)
	if !f.act.Called || f.secondary.calls.Load() != 2 {
		t.Errorf("switched=%v with %d secondary checks in 2 ticks, want one per tick", f.act.Called, f.secondary.calls.Load())
	}
}

func TestLoopWithoutSecondaryExportsNoSeries(t *testing.T) {
	f := newLoopFixture(t)
	f.loop.secondary = clusterRef{Role: "secondary", Region: "none"}
	f.tickAt(0)
	wantSeries(t, "observer_secondary_up")
}

// A secondary the SDK could not even connect to is configured, but not ready.
func TestLoopUncheckableSecondaryIsNotReady(t *testing.T) {
	f := newLoopFixture(t)
	f.loop.secondary.Prober = nil
	f.tickAt(0)
	wantSeries(t, "observer_secondary_up", "observer_secondary_up 0")
}

func TestLoopChecksClustersInParallel(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.delay, f.secondary.delay = 100*time.Millisecond, 100*time.Millisecond
	start := time.Now()
	f.tickAt(0)
	if f.secondary.calls.Load() != 1 {
		t.Fatal("the secondary was not checked")
	}
	if took := time.Since(start); took >= 180*time.Millisecond {
		t.Errorf("tick took %s, want both checks at the same time", took)
	}
}

func TestLoopAfterSwitchChecksOnlyActive(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	f.primary.diag = svchealth.Diagnosis{Cause: svchealth.CauseTimeout, Detail: "timeout"}
	f.tickAt(0)
	f.tickAt(30)
	before := f.primary.calls.Load()
	f.tickAt(35)
	if n := f.primary.calls.Load() - before; n != 0 {
		t.Errorf("%d checks of the old primary after the switch", n)
	}
	wantSeries(t, "observer_secondary_up")
	wantSeries(t, "observer_connection_error")
}

func twoConfigMaps() []actuator.Ref {
	return []actuator.Ref{{Namespace: "app-a", Name: "cb-conn"}, {Namespace: "app-b", Name: "cb-conn"}}
}

func configMapTargets(convergedB bool) []actuator.Target {
	refs := twoConfigMaps()
	return []actuator.Target{{Kind: "ConfigMap", Ref: refs[0], Converged: true}, {Kind: "ConfigMap", Ref: refs[1], Converged: convergedB}}
}

const (
	targetA = `observer_target_converged{kind="ConfigMap",target_name="cb-conn",target_namespace="app-a"} `
	targetB = `observer_target_converged{kind="ConfigMap",target_name="cb-conn",target_namespace="app-b"} `
)

func failoverTotal(t *testing.T) float64 {
	t.Helper()
	var n float64
	if _, err := fmt.Sscanf(strings.Join(series("observer_failover_total"), ""), "observer_failover_total %g", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLoopPartialSwitch(t *testing.T) {
	f := newLoopFixture(t)
	f.primary.up.Store(false)
	f.act.Switched, f.act.Patched, f.act.Targets, f.act.Err = false, 1, configMapTargets(false), errors.New("app-b: forbidden")
	before := failoverTotal(t)
	failovers := func() float64 { return failoverTotal(t) - before }

	f.tickAt(0)
	wantSeries(t, "observer_target_converged")
	f.tickAt(30)
	f.tickAt(35) // a retry of the same switch
	if failovers() != 1 || f.machine.Switched() || f.onSecondary {
		t.Errorf("partial: failovers=%v latched=%v on secondary=%v", failovers(), f.machine.Switched(), f.onSecondary)
	}
	wantSeries(t, "observer_active_region", `observer_active_region{region="region-a"} 0`, `observer_active_region{region="region-b"} 1`)
	wantSeries(t, "observer_target_converged", targetA+"1", targetB+"0")

	f.act.Switched, f.act.Targets, f.act.Err = true, configMapTargets(true), nil
	f.tickAt(40)
	if failovers() != 1 || !f.machine.Switched() || !f.onSecondary {
		t.Errorf("complete: failovers=%v latched=%v on secondary=%v", failovers(), f.machine.Switched(), f.onSecondary)
	}
	wantSeries(t, "observer_target_converged", targetA+"1", targetB+"1")
}

// The observer restarts in the middle of a switch.
func TestLoopSeedsPartialSwitch(t *testing.T) {
	f := newLoopFixture(t)
	f.cmRefs = twoConfigMaps()
	f.seed(false, f.cmRefs[1:])
	wantSeries(t, "observer_active_region", `observer_active_region{region="region-a"} 0`, `observer_active_region{region="region-b"} 1`)
	wantSeries(t, "observer_target_converged", targetA+"1", targetB+"0")

	before := failoverTotal(t)
	f.primary.up.Store(false)
	f.act.Patched, f.act.Targets = 1, configMapTargets(true)
	f.tickAt(0)
	f.tickAt(30)
	if !f.machine.Switched() || failoverTotal(t) != before {
		t.Errorf("latched=%v, failover count +%v, want the same switch to finish without a new count",
			f.machine.Switched(), failoverTotal(t)-before)
	}
}

func TestLoopSeedsColdStart(t *testing.T) {
	f := newLoopFixture(t)
	f.cmRefs = twoConfigMaps()
	f.seed(false, f.cmRefs)
	wantSeries(t, "observer_active_region", `observer_active_region{region="region-a"} 1`)
	wantSeries(t, "observer_target_converged")
}
