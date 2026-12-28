package main

import (
	"testing"
	"time"

	"github.com/couchbaselabs/couchbase-health-observer/pkg/svchealth"
)

func TestCauseLogDue(t *testing.T) {
	var c causeLog
	at := func(sec int) time.Time { return time.Unix(int64(sec), 0) }
	steps := []struct {
		sec     int
		cluster string
		cause   svchealth.Cause
		want    bool
	}{
		{0, "primary", svchealth.CauseNone, false},
		{5, "primary", svchealth.CauseTLS, true},
		{64, "primary", svchealth.CauseTLS, false},  // 59 s later
		{65, "primary", svchealth.CauseTLS, true},   // 60 s later
		{66, "secondary", svchealth.CauseTLS, true}, // counted per cluster
		{70, "primary", svchealth.CauseAuth, true},  // a new cause is logged at once
		{75, "primary", svchealth.CauseNone, true},  // the end is logged once
		{80, "primary", svchealth.CauseNone, false},
	}
	for _, s := range steps {
		if got := c.due(s.cluster, s.cause, at(s.sec)); got != s.want {
			t.Errorf("%s %q at %d s: due = %v, want %v", s.cluster, s.cause, s.sec, got, s.want)
		}
	}
}
