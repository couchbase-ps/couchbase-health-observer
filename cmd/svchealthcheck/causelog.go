package main

import (
	"log/slog"
	"time"

	"github.com/couchbaselabs/couchbase-health-observer/pkg/svchealth"
)

// causeLogEvery is how often a connection problem that lasts is logged again.
const causeLogEvery = 60 * time.Second

// causeLog decides when a connection cause is worth a log line: on every change,
// then once per causeLogEvery while it lasts. It keeps one state per cluster.
type causeLog struct {
	last map[string]causeSeen
}

type causeSeen struct {
	cause svchealth.Cause
	at    time.Time
}

func (c *causeLog) due(cluster string, cause svchealth.Cause, now time.Time) bool {
	seen := c.last[cluster] // zero value: no cause
	if cause == seen.cause && (cause == svchealth.CauseNone || now.Sub(seen.at) < causeLogEvery) {
		return false
	}
	if c.last == nil {
		c.last = map[string]causeSeen{}
	}
	c.last[cluster] = causeSeen{cause: cause, at: now}
	return true
}

// causeLevel is ERROR for a problem that needs a human and WARN for one that a
// failover or a restarted node solves.
func causeLevel(c svchealth.Cause) slog.Level {
	switch c {
	case svchealth.CauseTLS, svchealth.CauseAuth, svchealth.CauseBucket:
		return slog.LevelError
	}
	return slog.LevelWarn
}
