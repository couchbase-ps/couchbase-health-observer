package svchealth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbase/gocbcore/v10/memd"
)

var (
	errUntrusted = fmt.Errorf("check server ports: %w", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}})
	errRefused   = &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
)

func kvError(status memd.StatusCode, name string) error {
	return &gocb.KeyValueError{InnerError: gocb.ErrAuthenticationFailure, StatusCode: status, ErrorName: name, ErrorDescription: "desc"}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Cause
	}{
		{"nil", nil, CauseNone},
		{"dns", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "db.example.com"}}, CauseDNS},
		{"refused", errRefused, CauseRefused},
		{"deadline", context.DeadlineExceeded, CauseTimeout},
		{"dial timeout", &net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded}, CauseTimeout},
		{"sdk timeout", gocb.ErrTimeout, CauseTimeout},
		{"untrusted certificate", errUntrusted, CauseTLS},
		{"plain port", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, CauseTLS},
		// A TLS alert arrives INSIDE a net.OpError, so TLS must be tested first.
		{"alert", &net.OpError{Op: "remote error", Err: errors.New("tls: bad certificate")}, CauseTLS},
		{"wrong password", kvError(memd.StatusAuthError, "AUTH_ERROR"), CauseAuth},
		{"login rejected without a status", gocb.ErrAuthenticationFailure, CauseAuth},
		{"no access to the bucket", kvError(memd.StatusAccessError, "EACCESS"), CauseBucket},
		{"no bucket", gocb.ErrBucketNotFound, CauseBucket},
		{"connection closed", io.EOF, CauseOther},
	}
	for _, c := range cases {
		if got := classify(c.err); got != c.want {
			t.Errorf("%s: classify = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCauseRejected(t *testing.T) {
	for _, c := range []Cause{CauseTLS, CauseAuth} {
		if !c.Rejected() {
			t.Errorf("%s: a node that answered counts as rejected", c)
		}
	}
	for _, c := range []Cause{CauseNone, CauseDNS, CauseRefused, CauseTimeout, CauseBucket, CauseOther} {
		if c.Rejected() {
			t.Errorf("%q must not count as rejected: it would block a needed switch", c)
		}
	}
}

func TestDiagnose(t *testing.T) {
	const a, b = "10.0.0.1:11207", "10.0.0.2:11207"
	dialOK := func(context.Context, string) error { return nil }
	oneDead := func(_ context.Context, addr string) error {
		if addr == b {
			return errRefused
		}
		return nil
	}
	cases := []struct {
		name string
		dial func(context.Context, string) error
		sdk  error
		want Diagnosis
	}{
		{"every node answers, bad certificate", dialOK, errUntrusted,
			Diagnosis{Cause: CauseTLS, Detail: "x509: certificate signed by unknown authority"}},
		{"wrong password", dialOK, kvError(memd.StatusAuthError, "AUTH_ERROR"),
			Diagnosis{Cause: CauseAuth, Detail: "AUTH_ERROR: desc"}},
		// One dead node is a real outage, whatever the others say.
		{"one node dead, one with a bad certificate", oneDead, errUntrusted,
			Diagnosis{Cause: CauseRefused, Host: b, Detail: "connection refused"}},
		{"every node answers and the SDK sees no error", dialOK, nil,
			Diagnosis{Cause: CauseOther, Detail: "the nodes accept connections but the service check fails"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if got := diagnose(ctx, []string{a, b}, c.dial, func() error { return c.sdk }); got != c.want {
				t.Errorf("diagnose = %+v, want %+v", got, c.want)
			}
		})
	}
}

// The dials and the SDK call run together: a cycle must stay inside its budget.
func TestDiagnoseIsBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	block := make(chan struct{})
	defer close(block)
	start := time.Now()
	got := diagnose(ctx, []string{"a:1", "b:1"},
		func(context.Context, string) error { <-block; return nil },
		func() error { <-block; return nil })
	if el := time.Since(start); el > 250*time.Millisecond {
		t.Errorf("took %v, want about 100ms", el)
	}
	if got.Cause != CauseTimeout {
		t.Errorf("cause = %q, want timeout", got.Cause)
	}
}

type diagProber struct {
	MockProber
	diag    Diagnosis
	failing []string
	calls   int
}

func (d *diagProber) Diagnose(_ context.Context, failing []string) Diagnosis {
	d.calls++
	d.failing = failing
	return d.diag
}

func TestEvaluateAddsCause(t *testing.T) {
	d := &diagProber{diag: Diagnosis{Cause: CauseRefused, Host: "10.0.0.2:11210", Detail: "connection refused"}}
	d.Probes = []Probe{
		{Service: "kv", Host: "10.0.0.1", Addr: "10.0.0.1:11210", OK: true},
		{Service: "kv", Host: "10.0.0.2", Addr: "10.0.0.2:11210"},
		{Service: "query", Host: "10.0.0.3", Addr: "10.0.0.3:8093"}, // not critical: not checked
	}
	rep, probes := Evaluate(context.Background(), NewActiveProber(d), []string{"kv"}, "t")
	if rep.Status != "DOWN" || rep.Cause != CauseRefused || rep.CauseHost != "10.0.0.2:11210" || rep.CauseDetail != "connection refused" {
		t.Errorf("report = %+v", rep)
	}
	if len(probes) != 3 || strings.Join(d.failing, ",") != "10.0.0.2:11210" {
		t.Errorf("probes = %d, failing = %v, want only the failing critical endpoint", len(probes), d.failing)
	}
}

func TestEvaluateSkipsHealthyCluster(t *testing.T) {
	d := &diagProber{diag: Diagnosis{Cause: CauseOther}}
	d.Probes = []Probe{{Service: "kv", Host: "a", OK: true}, {Service: "query", Host: "b"}}
	rep, _ := Evaluate(context.Background(), d, []string{"kv"}, "t")
	if rep.Status != "DEGRADED" || rep.Cause != CauseNone || d.calls != 0 {
		t.Errorf("report = %+v, calls = %d, want no diagnosis", rep, d.calls)
	}
}

func TestPingsRunInParallel(t *testing.T) {
	slow := func(svc string) func() []Probe {
		return func() []Probe { time.Sleep(100 * time.Millisecond); return []Probe{{Service: svc}} }
	}
	start := time.Now()
	got := pingAll(slow("kv"), slow("query"))
	if el := time.Since(start); el > 180*time.Millisecond {
		t.Errorf("took %v, want about 100ms", el)
	}
	if len(got) != 2 || got[0].Service != "kv" || got[1].Service != "query" {
		t.Errorf("probes = %v, want kv then query", got)
	}
}

// Real SDK, real sockets: a TLS listener with an unknown certificate and a closed port.
func TestGocbProberDiagnose(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the SDK to bootstrap")
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closed.Addr().String()
	closed.Close()

	for want, conn := range map[Cause]string{
		CauseTLS:     "couchbases://" + selfSignedListener(t),
		CauseRefused: "couchbase://" + closedAddr,
	} {
		t.Run(string(want), func(t *testing.T) {
			t.Parallel()
			cluster, err := gocb.Connect(conn, gocb.ClusterOptions{Authenticator: gocb.PasswordAuthenticator{Username: "u", Password: "p"}})
			if err != nil {
				t.Fatal(err)
			}
			defer cluster.Close(nil)
			p := &GocbProber{Cluster: cluster, Bucket: cluster.Bucket("b"), Timeout: 500 * time.Millisecond, Conn: conn}
			var got Diagnosis
			for range 20 { // the SDK knows the cause after its first failed bootstrap
				if got = p.Diagnose(context.Background(), nil); got.Cause == want {
					return
				}
				time.Sleep(200 * time.Millisecond)
			}
			t.Errorf("diagnosis = %+v, want cause %q", got, want)
		})
	}
}

func TestEvaluateStatusPerCause(t *testing.T) {
	for cause, want := range map[Cause]string{
		CauseTLS: StatusUnknown, CauseAuth: StatusUnknown,
		CauseDNS: "DOWN", CauseRefused: "DOWN", CauseTimeout: "DOWN", CauseBucket: "DOWN", CauseOther: "DOWN", CauseNone: "DOWN",
	} {
		d := &diagProber{diag: Diagnosis{Cause: cause, Detail: "x"}}
		d.Probes = []Probe{{Service: "kv", Host: "a", Addr: "a:1"}}
		if rep, _ := Evaluate(context.Background(), d, []string{"kv"}, "t"); rep.Status != want {
			t.Errorf("%q: status = %s, want %s", cause, rep.Status, want)
		}
	}
}
