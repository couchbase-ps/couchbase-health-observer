package main

import (
	"github.com/couchbase/gocb/v2"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/creds"
)

// credPair is one login. The values stay behind pointers so a reload is seen by
// everything that holds the pair.
type credPair struct{ User, Pass *creds.Value }

func resolvePair(user, pass creds.Spec) (credPair, error) {
	u, err := creds.Resolve(user)
	if err != nil {
		return credPair{}, err
	}
	p, err := creds.Resolve(pass)
	if err != nil {
		return credPair{}, err
	}
	return credPair{User: u, Pass: p}, nil
}

// resolvePrimary builds the Couchbase login of the primary cluster. The defaults
// live here and not on the flags: a flag default would hide that nothing was set.
func resolvePrimary(user, pass, userFile, passFile string) (credPair, error) {
	return resolvePair(
		creds.Spec{Name: "Couchbase user", Flag: user, Env: "CB_USER", File: userFile, Default: "Administrator"},
		creds.Spec{Name: "Couchbase password", Flag: pass, Env: "CB_PASS", File: passFile, Default: "password"},
	)
}

func (p credPair) authenticator() gocb.PasswordAuthenticator {
	return gocb.PasswordAuthenticator{Username: p.User.Get(), Password: p.Pass.Get()}
}
