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

func TestResolveSecondary(t *testing.T) {
	t.Setenv("CB_SECONDARY_USER", "")
	t.Setenv("CB_SECONDARY_PASS", "")
	primary, err := resolvePrimary("obs", "one", "", "")
	if err != nil {
		t.Fatal(err)
	}

	same, err := resolveSecondary(primary, "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if same != primary {
		t.Error("nothing set: want the primary pair itself, so one reload covers both clusters")
	}

	own, err := resolveSecondary(primary, "obs-dr", "two", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if a := own.authenticator(); a.Username != "obs-dr" || a.Password != "two" {
		t.Errorf("authenticator = %q/%q, want the secondary pair", a.Username, a.Password)
	}

	for want, in := range map[string][2]string{
		"secondary credentials need a user and a password: password is missing": {"obs-dr", ""},
		"secondary credentials need a user and a password: user is missing":     {"", "two"},
	} {
		if _, err := resolveSecondary(primary, in[0], in[1], "", ""); err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
