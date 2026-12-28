package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/couchbaselabs/couchbase-health-observer/pkg/creds"
)

func TestPrimaryPairDefaults(t *testing.T) {
	t.Setenv("CB_USER", "")
	t.Setenv("CB_PASS", "")
	p, err := resolvePrimary("", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if a := p.authenticator(); a.Username != "Administrator" || a.Password != "password" {
		t.Errorf("authenticator = %q/%q, want the documented defaults", a.Username, a.Password)
	}
}

func TestPrimaryPairSources(t *testing.T) {
	passFile := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(passFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CB_USER", "from-env")
	p, err := resolvePrimary("", "", "", passFile)
	if err != nil {
		t.Fatal(err)
	}
	if a := p.authenticator(); a.Username != "from-env" || a.Password != "from-file" {
		t.Errorf("authenticator = %q/%q, want env user and file password", a.Username, a.Password)
	}
}

func TestResolvePairReportsEitherSide(t *testing.T) {
	bad := creds.Spec{Name: "x", File: filepath.Join(t.TempDir(), "absent")}
	good := creds.Spec{Name: "y", Flag: "v"}
	if _, err := resolvePair(bad, good); err == nil {
		t.Error("bad user file accepted")
	}
	if _, err := resolvePair(good, bad); err == nil {
		t.Error("bad password file accepted")
	}
}
