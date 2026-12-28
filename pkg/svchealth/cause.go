package svchealth

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"syscall"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbase/gocbcore/v10/memd"
)

// Cause says why a cluster is not reachable. The values are metric labels.
type Cause string

const (
	CauseNone    Cause = ""
	CauseDNS     Cause = "dns"     // the name does not resolve
	CauseRefused Cause = "refused" // the node refuses the TCP connection
	CauseTimeout Cause = "timeout" // the node does not answer
	CauseTLS     Cause = "tls"     // the node answers, TLS fails
	CauseAuth    Cause = "auth"    // the node answers, the login is rejected
	CauseBucket  Cause = "bucket"  // the login works, the bucket is missing or not permitted
	CauseOther   Cause = "other"
)

// Rejected reports whether the cluster answers and turns the observer away. Its
// health is then not known. A bucket problem is not in this group: the SDK cannot
// tell a missing permission from a lost bucket, and a lost bucket is an outage.
func (c Cause) Rejected() bool { return c == CauseTLS || c == CauseAuth }

// Diagnosis is the cause of one failed check.
type Diagnosis struct {
	Cause  Cause
	Host   string // host:port, empty when the cause covers every node
	Detail string // short text, never a credential
}

// Diagnoser finds out why a cluster failed. failing holds the host:port of the
// critical endpoints that did not answer; empty means no node is known yet.
type Diagnoser interface {
	Diagnose(ctx context.Context, failing []string) Diagnosis
}

// StatusUnknown means the cluster answers but rejects the observer (TLS or login).
// It says nothing about the health of the cluster, so it must never cause a switch.
const StatusUnknown = "UNKNOWN"

// Evaluate checks a cluster and, when it is DOWN, adds the cause. A cluster that
// rejects the observer is UNKNOWN, not DOWN.
func Evaluate(ctx context.Context, p Prober, critical []string, checkedAt string) (Report, []Probe) {
	probes, err := p.Probe(ctx)
	if err != nil {
		probes = nil // treat probe failure as nothing reachable -> DOWN
	}
	rep := Compute(probes, critical, checkedAt)
	d, ok := p.(Diagnoser)
	if rep.Status != "DOWN" || !ok {
		return rep, probes
	}
	diag := d.Diagnose(ctx, failingCritical(probes, critical))
	rep.Cause, rep.CauseHost, rep.CauseDetail = diag.Cause, diag.Host, diag.Detail
	if rep.Cause.Rejected() {
		rep.Status = StatusUnknown
	}
	return rep, probes
}

func failingCritical(probes []Probe, critical []string) []string {
	isCritical := make(map[string]bool, len(critical))
	for _, c := range critical {
		isCritical[c] = true
	}
	var out []string
	for _, p := range probes {
		if !p.OK && p.Addr != "" && isCritical[p.Service] {
			out = append(out, p.Addr)
		}
	}
	return out
}

// diagnose opens a TCP connection to each address and asks the SDK for its last
// connection error, all at the same time. A node that does not accept TCP decides
// the cause: that is a real outage, whatever the other nodes answer.
func diagnose(ctx context.Context, addrs []string, dial func(context.Context, string) error, sdk func() error) Diagnosis {
	async := func(f func() error) <-chan error {
		ch := make(chan error, 1)
		go func() { ch <- f() }()
		return ch
	}
	wait := func(ch <-chan error) error {
		select {
		case err := <-ch:
			return err
		case <-ctx.Done():
			// A result that is ready wins over a deadline that is over.
			select {
			case err := <-ch:
				return err
			default:
				return ctx.Err()
			}
		}
	}

	sdkErr := async(sdk)
	dials := make([]<-chan error, len(addrs))
	for i, a := range addrs {
		dials[i] = async(func() error { return dial(ctx, a) })
	}
	for i, ch := range dials {
		if err := wait(ch); err != nil {
			return Diagnosis{Cause: classify(err), Host: addrs[i], Detail: detail(err)}
		}
	}
	if err := wait(sdkErr); err != nil {
		return Diagnosis{Cause: classify(err), Detail: detail(err)}
	}
	return Diagnosis{Cause: CauseOther, Detail: "the nodes accept connections but the service check fails"}
}

// classify maps a dial or SDK error to a cause.
func classify(err error) Cause {
	var (
		cert   *tls.CertificateVerificationError
		record tls.RecordHeaderError
		kv     *gocb.KeyValueError
		dns    *net.DNSError
		netErr net.Error
	)
	switch {
	case err == nil:
		return CauseNone
	// TLS first: a TLS alert arrives inside a net.OpError and has no type of its own.
	case errors.As(err, &cert), errors.As(err, &record), strings.Contains(err.Error(), "tls: "):
		return CauseTLS
	case errors.As(err, &kv) && kv.StatusCode == memd.StatusAccessError, errors.Is(err, gocb.ErrBucketNotFound):
		return CauseBucket
	case errors.Is(err, gocb.ErrAuthenticationFailure):
		return CauseAuth
	case errors.As(err, &dns):
		return CauseDNS
	case errors.Is(err, syscall.ECONNREFUSED):
		return CauseRefused
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, gocb.ErrTimeout),
		errors.As(err, &netErr) && netErr.Timeout():
		return CauseTimeout
	default:
		return CauseOther
	}
}

// detail is the innermost message. The SDK wraps it in layers of JSON context.
func detail(err error) string {
	var kv *gocb.KeyValueError
	if errors.As(err, &kv) && kv.ErrorName != "" {
		return kv.ErrorName + ": " + kv.ErrorDescription
	}
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			break
		}
		err = inner
	}
	msg, _, _ := strings.Cut(err.Error(), " | {")
	return msg
}
