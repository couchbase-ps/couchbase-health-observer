package svchealth

import (
	"context"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbaselabs/gocbconnstr/v2"
)

// GocbProber pings the cluster's services and maps each endpoint to a Probe.
// KV ping requires a bucket; cluster-level services (query/search/analytics/mgmt)
// are pinged at the cluster level.
type GocbProber struct {
	Cluster *gocb.Cluster
	Bucket  *gocb.Bucket  // for KV ping
	Timeout time.Duration // per-ping bound; 0 uses the gocb default (may block until bootstrap)
	Conn    string        // connection string, to check its nodes before any cluster map is known
}

// Probe runs both pings at the same time, so one check takes at most Timeout.
func (g *GocbProber) Probe(_ context.Context) ([]Probe, error) {
	return pingAll(g.pingKV, g.pingServices), nil
}

func (g *GocbProber) pingKV() []Probe {
	if g.Bucket == nil {
		return nil
	}
	pr, err := g.Bucket.Ping(&gocb.PingOptions{
		ServiceTypes: []gocb.ServiceType{gocb.ServiceTypeKeyValue},
		Timeout:      g.Timeout,
	})
	if err != nil {
		return nil
	}
	return mapReports(pr)
}

// pingServices covers the cluster-level data-serving services. Management (8091) is
// intentionally excluded: it is present on every node and is not a workload service.
// Services with no deployed node yield placeholder (empty-host) reports, which
// Compute drops.
func (g *GocbProber) pingServices() []Probe {
	pr, err := g.Cluster.Ping(&gocb.PingOptions{
		ServiceTypes: []gocb.ServiceType{
			gocb.ServiceTypeQuery, gocb.ServiceTypeSearch, gocb.ServiceTypeAnalytics,
		},
		Timeout: g.Timeout,
	})
	if err != nil {
		return nil
	}
	return mapReports(pr)
}

// pingAll runs the pings in parallel and keeps their order in the result.
func pingAll(pings ...func() []Probe) []Probe {
	results := make([][]Probe, len(pings))
	var wg sync.WaitGroup
	for i, ping := range pings {
		wg.Go(func() { results[i] = ping() })
	}
	wg.Wait()
	return slices.Concat(results...)
}

// Diagnose finds the cause of a failed check, within Timeout.
func (g *GocbProber) Diagnose(ctx context.Context, failing []string) Diagnosis {
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if len(failing) == 0 {
		seeds, err := g.seeds(ctx)
		if err != nil {
			return Diagnosis{Cause: classify(err), Detail: detail(err)}
		}
		failing = seeds
	}
	return diagnose(ctx, failing, dialTCP, func() error { return g.lastError(timeout) })
}

// seeds resolves the nodes of the connection string, SRV records included. It runs
// at check time and not at startup, so it sees what the SDK sees now.
func (g *GocbProber) seeds(ctx context.Context) ([]string, error) {
	type result struct {
		addrs []string
		err   error
	}
	ch := make(chan result, 1)
	go func() { // the SRV lookup takes no context
		spec, err := gocbconnstr.Parse(g.Conn)
		if err != nil {
			ch <- result{err: err}
			return
		}
		resolved, err := gocbconnstr.Resolve(spec)
		if err != nil {
			ch <- result{err: err}
			return
		}
		var addrs []string
		for _, h := range resolved.MemdHosts {
			addrs = append(addrs, net.JoinHostPort(h.Host, strconv.Itoa(h.Port)))
		}
		ch <- result{addrs: addrs}
	}()
	select {
	case r := <-ch:
		return r.addrs, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// lastError returns the typed error of the SDK's last connection attempt, nil when
// KV is connected. The SDK logger shows the same error but is global: a log line
// cannot tell the primary from the secondary.
func (g *GocbProber) lastError(timeout time.Duration) error {
	if g.Bucket == nil {
		return nil
	}
	return g.Bucket.WaitUntilReady(timeout, &gocb.WaitUntilReadyOptions{
		ServiceTypes:  []gocb.ServiceType{gocb.ServiceTypeKeyValue},
		RetryStrategy: stopOnConnectionError{},
	})
}

// stopOnConnectionError makes WaitUntilReady return the first connection error
// instead of waiting for the timeout, which would hide it. gocb does not export
// these two reasons, so they are matched by their description.
type stopOnConnectionError struct{}

func (stopOnConnectionError) RetryAfter(_ gocb.RetryRequest, reason gocb.RetryReason) gocb.RetryAction {
	switch reason.Description() {
	case "CONNECTION_ERROR", "BUCKET_NOT_READY":
		return &gocb.NoRetryRetryAction{}
	}
	return &gocb.WithDurationRetryAction{WithDuration: 100 * time.Millisecond}
}

func dialTCP(ctx context.Context, addr string) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

func mapReports(pr *gocb.PingResult) []Probe {
	var out []Probe
	for svc, reports := range pr.Services {
		name := serviceName(svc)
		for _, r := range reports {
			out = append(out, Probe{Service: name, Host: hostOnly(r.Remote), Addr: addrOnly(r.Remote), OK: r.State == gocb.PingStateOk})
		}
	}
	return out
}

func serviceName(s gocb.ServiceType) string {
	switch s {
	case gocb.ServiceTypeKeyValue:
		return "kv"
	case gocb.ServiceTypeQuery:
		return "query"
	case gocb.ServiceTypeSearch:
		return "search"
	case gocb.ServiceTypeAnalytics:
		return "analytics"
	case gocb.ServiceTypeManagement:
		return "management"
	default:
		return "other"
	}
}

// addrOnly strips the scheme of an endpoint and keeps the port.
func addrOnly(remote string) string {
	if i := strings.Index(remote, "://"); i >= 0 {
		return remote[i+3:]
	}
	return remote
}

func hostOnly(hostport string) string {
	// Query/search endpoints arrive as "http://host:port"; strip the scheme so a
	// node maps to a single host (KV endpoints have none). Without this the same
	// node shows up twice (e.g. "10.0.0.3" and "http://10.0.0.3") in the per-node
	// view and inflates the node count.
	if i := strings.Index(hostport, "://"); i >= 0 {
		hostport = hostport[i+3:]
	}
	for i := len(hostport) - 1; i >= 0; i-- {
		if hostport[i] == ':' {
			return hostport[:i]
		}
	}
	return hostport
}
