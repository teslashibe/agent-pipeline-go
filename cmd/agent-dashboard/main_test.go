package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

type fakeCollector struct {
	snap *pipeline.DashboardSnapshot
	err  error
}

func (f fakeCollector) Collect(context.Context) (*pipeline.DashboardSnapshot, error) {
	return f.snap, f.err
}

func TestDashboardAPIHandler(t *testing.T) {
	t.Parallel()
	snap := &pipeline.DashboardSnapshot{
		GeneratedAt:  time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC),
		StateDir:     t.TempDir(),
		RunningCount: 1,
		Pipelines:    []pipeline.DashboardPipeline{{ID: "p1", DisplayStatus: "running"}},
	}
	mux := newMux(fakeCollector{snap: snap}, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	req := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var got pipeline.DashboardSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.RunningCount != 1 || got.Pipelines[0].ID != "p1" {
		t.Fatalf("snapshot = %#v", got)
	}
}

func TestHealthzHandler(t *testing.T) {
	t.Parallel()
	mux := newMux(fakeCollector{}, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("healthz status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestLocalAddressValidation(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"127.0.0.1:8787", "localhost:8787", "[::1]:8787"} {
		if !isLocalAddress(addr) {
			t.Fatalf("%s should be local", addr)
		}
	}
	if isLocalAddress("0.0.0.0:8787") {
		t.Fatal("0.0.0.0 should not be allowed")
	}
}
