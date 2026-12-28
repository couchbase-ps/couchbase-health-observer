// Package creds resolves one credential from a flag, an environment variable or a
// file. Files are how secret managers deliver credentials to a pod. No error in
// this package ever shows a credential value.
package creds

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// Spec names the places one credential can come from.
type Spec struct {
	Name    string // used in messages, e.g. "Couchbase password"
	Flag    string // flag value
	Env     string // environment variable name
	File    string // file path
	Default string // used when nothing else is set
}

// Value is one resolved credential.
type Value struct {
	name, val, source, path string
}

// Resolve reads the credential. A flag wins over the environment variable. A file
// next to either one is an error: guessing which was meant would log in with a
// stale credential.
func Resolve(s Spec) (*Value, error) {
	v := &Value{name: s.Name, path: s.File}
	env := ""
	if s.Env != "" {
		env = os.Getenv(s.Env)
	}
	switch {
	case s.File != "":
		if s.Flag != "" || env != "" {
			return nil, fmt.Errorf("%s: set a value or a file, not both", s.Name)
		}
		val, err := readFile(s.File)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		v.val, v.source = val, "file"
	case s.Flag != "":
		v.val, v.source = s.Flag, "flag"
	case env != "":
		v.val, v.source = env, "env"
	case s.Default != "":
		v.val, v.source = s.Default, "default"
	default:
		v.source = "none"
	}
	return v, nil
}

// Get returns the current value.
func (v *Value) Get() string { return v.val }

// Source reports where the value came from: file, flag, env, default or none.
func (v *Value) Source() string { return v.source }

// Name is the label from the Spec, for messages.
func (v *Value) Name() string { return v.name }

// Reload reads the file again and reports whether the value changed. A missing or
// empty file is an error and keeps the last good value: secret managers replace
// files, and a login must survive that moment. Without a file it does nothing.
func (v *Value) Reload() (changed bool, err error) {
	if v.path == "" {
		return false, nil
	}
	val, err := readFile(v.path)
	if err != nil || val == v.val {
		return false, err
	}
	v.val = val
	return true, nil
}

// readFile drops ONE trailing line break, which most tools add. Everything else
// is kept: a password may end in a space.
func readFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", fmt.Errorf("cannot read %s: %w", path, err)
	}
	val := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if val == "" {
		return "", fmt.Errorf("file %s is empty", path)
	}
	return val, nil
}
