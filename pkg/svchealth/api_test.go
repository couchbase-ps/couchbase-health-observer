package svchealth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandlerDownReturns503(t *testing.T) {
	pr := MockProber{Probes: []Probe{p("kv", "d1", true), p("kv", "d2", false)}}
	h := &Handler{Prober: pr, Critical: []string{"kv"}, Now: func() string { return "t" }}
	req := httptest.NewRequest("GET", "/health/couchbase", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	var r Report
	json.Unmarshal(w.Body.Bytes(), &r)
	if r.Status != "DOWN" || r.Services["kv"].Status != "DOWN" {
		t.Errorf("body = %+v", r)
	}
}

func TestHandlerUpReturns200(t *testing.T) {
	pr := MockProber{Probes: []Probe{p("kv", "d1", true), p("query", "q1", true)}}
	h := &Handler{Prober: pr, Critical: []string{"kv"}, Now: func() string { return "t" }}
	req := httptest.NewRequest("GET", "/health/couchbase", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (all services up)", w.Code)
	}
	var r Report
	json.Unmarshal(w.Body.Bytes(), &r)
	if r.Status != "UP" {
		t.Errorf("status = %s, want UP", r.Status)
	}
}

func TestHandlerDegradedReturns200(t *testing.T) {
	// Non-critical service down -> DEGRADED, but still served 200: critical kv is fine,
	// so the ALB target stays healthy and no failover is triggered.
	pr := MockProber{Probes: []Probe{p("kv", "d1", true), p("query", "q1", false)}}
	h := &Handler{Prober: pr, Critical: []string{"kv"}, Now: func() string { return "t" }}
	req := httptest.NewRequest("GET", "/health/couchbase", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (degraded, kv still up)", w.Code)
	}
	var r Report
	json.Unmarshal(w.Body.Bytes(), &r)
	if r.Status != "DEGRADED" {
		t.Errorf("status = %s, want DEGRADED", r.Status)
	}
}

func TestHandlerUnknownReturns200(t *testing.T) {
	d := &diagProber{diag: Diagnosis{Cause: CauseAuth, Detail: "AUTH_ERROR: Authentication failed"}}
	d.Probes = []Probe{p("kv", "d1", false)}
	h := &Handler{Prober: d, Critical: []string{"kv"}, Now: func() string { return "t" }}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/health/couchbase", nil))
	if w.Code != http.StatusOK {
		t.Errorf("code = %d, want 200: a rejected observer says nothing about the cluster", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "UNKNOWN" || body["cause"] != "auth" {
		t.Errorf("body = %v", body)
	}
}
