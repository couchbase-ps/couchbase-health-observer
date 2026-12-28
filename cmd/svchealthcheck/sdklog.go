package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbaselabs/couchbase-health-observer/pkg/obslog"
)

// sdkLogger sends the Couchbase SDK log to the observer log. Even SDK errors go to
// debug: the SDK repeats them for every connection attempt, and the observer
// already logs the cause once, in clear words.
type sdkLogger struct{ log *slog.Logger }

func (s sdkLogger) Log(level gocb.LogLevel, _ int, format string, v ...any) error {
	lvl := slog.LevelDebug
	if level > gocb.LogInfo {
		lvl = obslog.LevelTrace
	}
	ctx := context.Background()
	if s.log.Enabled(ctx, lvl) {
		s.log.Log(ctx, lvl, "sdk", "line", fmt.Sprintf(format, v...))
	}
	return nil
}
