package creds

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const envKey = "OBSERVER_CREDS_TEST"

func write(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "value")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Only ONE trailing line break goes: a password may end in a space or a newline.
func TestResolveFile(t *testing.T) {
	for in, want := range map[string]string{
		"s3cret":     "s3cret",
		"s3cret\n":   "s3cret",
		"s3cret\r\n": "s3cret",
		"s3cret \n":  "s3cret ",
		"a\n\n":      "a\n",
	} {
		v, err := Resolve(Spec{Name: "Couchbase password", File: write(t, in), Default: "d"})
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if v.Get() != want || v.Source() != "file" {
			t.Errorf("%q: got %q from %s, want %q from file", in, v.Get(), v.Source(), want)
		}
	}
}

func TestResolveOrder(t *testing.T) {
	cases := []struct {
		name, flag, env, def, want, source string
	}{
		{"flag wins over env", "f", "e", "d", "f", "flag"},
		{"env wins over default", "", "e", "d", "e", "env"},
		{"default", "", "", "d", "d", "default"},
		{"nothing set", "", "", "", "", "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(envKey, c.env)
			v, err := Resolve(Spec{Name: "x", Flag: c.flag, Env: envKey, Default: c.def})
			if err != nil {
				t.Fatal(err)
			}
			if v.Get() != c.want || v.Source() != c.source {
				t.Errorf("got %q from %s, want %q from %s", v.Get(), v.Source(), c.want, c.source)
			}
		})
	}
}

func TestResolveConflicts(t *testing.T) {
	const want = "Couchbase password: set a value or a file, not both"
	for name, s := range map[string]Spec{
		"file and flag": {Flag: "s3cret"},
		"file and env":  {Env: envKey},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(envKey, "s3cret")
			s.Name, s.File = "Couchbase password", write(t, "other")
			_, err := Resolve(s)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error shows the value: %v", err)
			}
		})
	}
}

func TestResolveBadFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	for _, p := range []string{missing, write(t, ""), write(t, "\n")} {
		_, err := Resolve(Spec{Name: "Couchbase user", File: p})
		if err == nil || !strings.Contains(err.Error(), "Couchbase user") || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: err = %v, want the name and the path", p, err)
		}
	}
}
