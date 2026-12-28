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

func TestReload(t *testing.T) {
	p := write(t, "a\n")
	v, err := Resolve(Spec{Name: "Couchbase password", File: p})
	if err != nil {
		t.Fatal(err)
	}
	step := func(name string, change func(), wantChanged, wantErr bool, want string) {
		t.Helper()
		change()
		changed, err := v.Reload()
		if changed != wantChanged || (err != nil) != wantErr || v.Get() != want {
			t.Errorf("%s: changed=%v err=%v value=%q, want changed=%v err=%v value=%q",
				name, changed, err, v.Get(), wantChanged, wantErr, want)
		}
	}
	set := func(s string) func() {
		return func() {
			if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	step("no change", func() {}, false, false, "a")
	step("new value", set("b\n"), true, false, "b")
	step("emptied keeps the last value", set(""), false, true, "b")
	step("removed keeps the last value", func() { os.Remove(p) }, false, true, "b")
	step("back with a new value", set("c"), true, false, "c")
}

func TestReloadWithoutFile(t *testing.T) {
	v, err := Resolve(Spec{Name: "x", Flag: "f"})
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := v.Reload(); changed || err != nil || v.Get() != "f" {
		t.Errorf("changed=%v err=%v value=%q, want an untouched flag value", changed, err, v.Get())
	}
}
