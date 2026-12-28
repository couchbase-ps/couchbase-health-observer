package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/obslog"
)

func TestSDKLogLevels(t *testing.T) {
	cases := []struct {
		at   slog.Level
		sdk  gocb.LogLevel
		want bool
	}{
		{slog.LevelInfo, gocb.LogError, false}, // the observer logs the cause itself
		{slog.LevelDebug, gocb.LogError, true},
		{slog.LevelDebug, gocb.LogWarn, true},
		{slog.LevelDebug, gocb.LogInfo, true},
		{slog.LevelDebug, gocb.LogDebug, false},
		{obslog.LevelTrace, gocb.LogDebug, true},
		{obslog.LevelTrace, gocb.LogSched, true},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		l := sdkLogger{log: obslog.NewHuman(&buf, c.at)}
		if err := l.Log(c.sdk, 0, "dial %s failed", "10.0.0.1"); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(buf.String(), "SDK: dial 10.0.0.1 failed"); got != c.want {
			t.Errorf("level %v, SDK level %v: shown = %v, want %v (%q)", c.at, c.sdk, got, c.want, buf.String())
		}
	}
}
