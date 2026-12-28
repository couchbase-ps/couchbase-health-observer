package main

import (
	"log/slog"
	"time"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/creds"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/notify"
)

// reloadWarnEvery limits the warning about a credential file that stays bad.
const reloadWarnEvery = 60 * time.Second

// authSetter is the part of *gocb.Cluster a rotation needs. The new login applies
// to new connections; open ones stay up.
type authSetter interface {
	SetAuthenticator(gocb.SetAuthenticatorOptions) error
}

// loginReload is one Couchbase login and every cluster connection that uses it.
type loginReload struct {
	pair     credPair
	clusters []authSetter
	pending  bool // a new value is not applied everywhere yet
}

// webhookReload updates the notifier in place. Both run on the loop goroutine.
type webhookReload struct {
	notifier *notify.HTTP
	pair     credPair
	headers  *creds.Value
	pending  bool // the header file changed and is not applied yet
}

// reloader applies rotated credential files. run is called once per loop cycle;
// credentials that did not come from a file never change.
type reloader struct {
	logins  []*loginReload
	webhook *webhookReload // nil when the webhook actuator is off
	log     *slog.Logger
	now     func() time.Time

	lastWarn map[string]time.Time
}

func (r *reloader) run() {
	for _, l := range r.logins {
		if r.read(l.pair) {
			l.pending = true
		}
		if l.pending {
			l.pending = !r.apply(l)
		}
	}
	if w := r.webhook; w != nil {
		if r.read(w.pair) {
			w.notifier.User, w.notifier.Pass = w.pair.User.Get(), w.pair.Pass.Get()
		}
		if r.readOne(w.headers) {
			w.pending = true
		}
		if w.pending {
			headers, err := resolveHeaders(nil, w.headers)
			if err != nil {
				r.warn(w.headers.Name(), err)
				return
			}
			w.notifier.Headers, w.pending = headers, false
		}
	}
}

// apply gives the login to every cluster and reports whether all of them took it.
func (r *reloader) apply(l *loginReload) bool {
	ok := true
	for _, c := range l.clusters {
		if err := c.SetAuthenticator(gocb.SetAuthenticatorOptions{Authenticator: l.pair.authenticator()}); err != nil {
			r.warn("the Couchbase login", err)
			ok = false
		}
	}
	return ok
}

// read reloads both halves of a pair, never only the first one.
func (r *reloader) read(p credPair) bool {
	user, pass := r.readOne(p.User), r.readOne(p.Pass)
	return user || pass
}

func (r *reloader) readOne(v *creds.Value) bool {
	changed, err := v.Reload()
	if err != nil {
		r.warn(v.Name(), err)
	}
	if changed {
		r.log.Info("credentials_reloaded", "name", v.Name())
	}
	return changed
}

func (r *reloader) warn(name string, err error) {
	now := r.now()
	if last, ok := r.lastWarn[name]; ok && now.Sub(last) < reloadWarnEvery {
		return
	}
	if r.lastWarn == nil {
		r.lastWarn = map[string]time.Time{}
	}
	r.lastWarn[name] = now
	r.log.Warn("credentials_reload_failed", "name", name, "err", err.Error())
}
