package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

//go:embed static/*
var staticFiles embed.FS

type snapshotCollector interface {
	Collect(ctx context.Context) (*pipeline.DashboardSnapshot, error)
}

func main() {
	log.SetPrefix("agent-dashboard: ")
	addr := flag.String("addr", envString("AGENT_DASHBOARD_ADDR", "127.0.0.1:8787"), "local listen address")
	repo := flag.String("repo", envString("AGENT_DASHBOARD_REPO", envString("AGENT_DEFAULT_REPO", "")), "GitHub repo as owner/name")
	stateDirs := flag.String("state-dirs", envString("AGENT_DASHBOARD_STATE_DIRS", ""), "comma-separated dashboard state directories")
	stateGlobs := flag.String("state-globs", envString("AGENT_DASHBOARD_STATE_GLOBS", ""), "comma-separated dashboard state directory glob patterns")
	queueLabels := flag.String("queue-labels", envString("AGENT_DASHBOARD_QUEUE_LABELS", "agent:ready-for-dev,agent:intake-ready,agent:scoped-ticket"), "comma-separated issue queue labels")
	issueLimit := flag.Int("issue-limit", envInt("AGENT_DASHBOARD_ISSUE_LIMIT", pipeline.DefaultDashboardIssueLimit), "queued issue limit")
	prLimit := flag.Int("pr-limit", envInt("AGENT_DASHBOARD_PR_LIMIT", pipeline.DefaultDashboardPRLimit), "recent PR limit")
	skipGitHub := flag.Bool("skip-github", envBool("AGENT_DASHBOARD_SKIP_GITHUB", false), "skip GitHub reads")
	smoke := flag.Bool("smoke", false, "collect one dashboard snapshot as JSON and exit")
	flag.Parse()

	collector := pipeline.DashboardCollector{
		Store:       pipeline.NewDiskStore(),
		StateDirs:   splitCSV(*stateDirs),
		StateGlobs:  splitCSV(*stateGlobs),
		GitHub:      pipeline.NewGH(""),
		Repo:        strings.TrimSpace(*repo),
		QueueLabels: splitCSV(*queueLabels),
		IssueLimit:  *issueLimit,
		PRLimit:     *prLimit,
		SkipGitHub:  *skipGitHub,
	}
	if *smoke {
		snap, err := collector.Collect(context.Background())
		if err != nil {
			log.Fatal(err)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(snap); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := serve(*addr, collector); err != nil {
		log.Fatal(err)
	}
}

func serve(addr string, collector snapshotCollector) error {
	if !isLocalAddress(addr) {
		return fmt.Errorf("dashboard is read-only but must bind to localhost; got %q", addr)
	}
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return err
	}
	mux := newMux(collector, static)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("serving read-only dashboard at http://%s", addr)
	return srv.ListenAndServe()
}

func newMux(collector snapshotCollector, static fs.FS) *http.ServeMux {
	mux := http.NewServeMux()
	fileServer := http.FileServer(http.FS(static))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/api/dashboard", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		snap, err := collector.Collect(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(w).Encode(snap); err != nil {
			log.Printf("encode snapshot: %v", err)
		}
	})
	mux.Handle("/", fileServer)
	return mux
}

func isLocalAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}
