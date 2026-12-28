package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/creds"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/notify"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/obslog"
)

type fakeCluster struct {
	err  error
	seen []string
}

func (f *fakeCluster) SetAuthenticator(o gocb.SetAuthenticatorOptions) error {
	a := o.Authenticator.(gocb.PasswordAuthenticator)
	f.seen = append(f.seen, a.Username+"/"+a.Password)
	return f.err
}

type reloadFixture struct {
	*reloader
	dir   string
	log   bytes.Buffer
	clock time.Time
}

func newReloadFixture(t *testing.T) *reloadFixture {
	f := &reloadFixture{dir: t.TempDir(), clock: time.Unix(0, 0)}
	f.reloader = &reloader{log: obslog.NewHuman(&f.log, obslog.LevelTrace), now: func() time.Time { return f.clock }}
	return f
}

func (f *reloadFixture) put(t *testing.T, name, val string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(val), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *reloadFixture) file(t *testing.T, label, name, val string) *creds.Value {
	t.Helper()
	f.put(t, name, val)
	v, err := creds.Resolve(creds.Spec{Name: label, File: filepath.Join(f.dir, name)})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (f *reloadFixture) count(s string) int { return strings.Count(f.log.String(), s) }

func TestReloadAppliesToEveryClusterOnce(t *testing.T) {
	f := newReloadFixture(t)
	a, b := &fakeCluster{}, &fakeCluster{}
	pair := credPair{f.file(t, "Couchbase user", "u", "obs"), f.file(t, "Couchbase password", "p", "old")}
	f.logins = []*loginReload{{pair: pair, clusters: []authSetter{a, b}}}

	f.run()
	if len(a.seen) != 0 {
		t.Fatalf("applied without a change: %v", a.seen)
	}
	f.put(t, "p", "new\n")
	f.run()
	f.run()
	for _, c := range []*fakeCluster{a, b} {
		if strings.Join(c.seen, ",") != "obs/new" {
			t.Errorf("applied %v, want one obs/new", c.seen)
		}
	}
	if f.count("Reloaded Couchbase password from file") != 1 {
		t.Errorf("log:\n%s", f.log.String())
	}
	if f.count("new") != 0 {
		t.Errorf("the log shows the password:\n%s", f.log.String())
	}
}

func TestReloadRetriesFailedApply(t *testing.T) {
	f := newReloadFixture(t)
	c := &fakeCluster{err: errors.New("agent closed")}
	pair := credPair{f.file(t, "Couchbase user", "u", "obs"), f.file(t, "Couchbase password", "p", "old")}
	f.logins = []*loginReload{{pair: pair, clusters: []authSetter{c}}}
	f.put(t, "p", "new")
	f.run()
	c.err = nil
	f.run()
	f.run()
	if len(c.seen) != 2 {
		t.Errorf("applied %d times, want a retry and then nothing", len(c.seen))
	}
	if f.count("agent closed") != 1 {
		t.Errorf("log:\n%s", f.log.String())
	}
}

func TestReloadWarnsOncePerMinute(t *testing.T) {
	f := newReloadFixture(t)
	c := &fakeCluster{}
	pair := credPair{f.file(t, "Couchbase user", "u", "obs"), f.file(t, "Couchbase password", "p", "old")}
	f.logins = []*loginReload{{pair: pair, clusters: []authSetter{c}}}
	f.put(t, "p", "")
	const warn = "Cannot reload Couchbase password, keeping the last value"
	for _, s := range []struct{ sec, want int }{{0, 1}, {59, 1}, {60, 2}} {
		f.clock = time.Unix(int64(s.sec), 0)
		f.run()
		if got := f.count(warn); got != s.want {
			t.Errorf("at %d s: %d warnings, want %d\n%s", s.sec, got, s.want, f.log.String())
		}
	}
	if len(c.seen) != 0 {
		t.Errorf("applied a bad file: %v", c.seen)
	}
}

func TestReloadWebhook(t *testing.T) {
	f := newReloadFixture(t)
	h := &notify.HTTP{User: "ci", Pass: "old", Headers: []notify.Header{{Key: "PRIVATE-TOKEN", Value: "one"}}}
	f.webhook = &webhookReload{
		notifier: h,
		pair:     credPair{f.file(t, "webhook user", "wu", "ci"), f.file(t, "webhook password", "wp", "old")},
		headers:  f.file(t, "webhook headers", "wh", "PRIVATE-TOKEN: one"),
	}
	f.put(t, "wp", "new")
	f.put(t, "wh", "PRIVATE-TOKEN: two\n")
	f.run()
	if h.Pass != "new" || len(h.Headers) != 1 || h.Headers[0].Value != "two" {
		t.Errorf("notifier = %q %+v, want the new password and header", h.Pass, h.Headers)
	}
	f.put(t, "wh", "broken")
	f.run()
	if len(h.Headers) != 1 || h.Headers[0].Value != "two" {
		t.Errorf("headers = %+v, want the last good set", h.Headers)
	}
	if f.count("Cannot reload webhook headers") != 1 {
		t.Errorf("log:\n%s", f.log.String())
	}
}
