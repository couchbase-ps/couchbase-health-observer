package main

import (
	"errors"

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

// resolveSecondary builds the login of the secondary cluster. With nothing set it
// returns the primary pair itself, so one reload covers both clusters. Half a pair
// is an error: filling the gap from the primary would log in with a mix.
func resolveSecondary(primary credPair, user, pass, userFile, passFile string) (credPair, error) {
	p, err := resolvePair(
		creds.Spec{Name: "secondary Couchbase user", Flag: user, Env: "CB_SECONDARY_USER", File: userFile},
		creds.Spec{Name: "secondary Couchbase password", Flag: pass, Env: "CB_SECONDARY_PASS", File: passFile},
	)
	if err != nil {
		return credPair{}, err
	}
	hasUser, hasPass := p.User.Get() != "", p.Pass.Get() != ""
	switch {
	case !hasUser && !hasPass:
		return primary, nil
	case !hasPass:
		return credPair{}, errors.New("secondary credentials need a user and a password: password is missing")
	case !hasUser:
		return credPair{}, errors.New("secondary credentials need a user and a password: user is missing")
	}
	return p, nil
}
