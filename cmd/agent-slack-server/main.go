package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
	"github.com/teslashibe/agent-pipeline-go/internal/slack"
)

func main() {
	log.SetPrefix("agent-slack-server: ")
	if hasArg("-smoke") {
		if err := runSmoke(); err != nil {
			log.Fatalf("smoke: %v", err)
		}
		fmt.Println("agent-slack-server smoke ok")
		return
	}
	cfg, err := pipeline.LoadSlackServerConfigFromEnv()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	server, err := slack.NewSlackHTTPServerFromConfig(cfg, pipeline.NewGH(""))
	if err != nil {
		log.Fatalf("server: %v", err)
	}
	log.Printf("listening on %s", cfg.Addr)
	httpServer := &http.Server{Addr: cfg.Addr, Handler: server.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	if err := httpServer.ListenAndServe(); err != nil {
		log.Fatalf("http: %v", err)
	}
}

func hasArg(want string) bool {
	for _, arg := range os.Args[1:] {
		if arg == want {
			return true
		}
	}
	return false
}

func runSmoke() error {
	server := &slack.SlackHTTPServer{
		SigningSecret: "smoke-secret",
		StartWorker: func(context.Context, string, bool) error {
			return nil
		},
	}
	handler := server.Handler()
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/healthz", nil)
	if err != nil {
		return err
	}
	rec := &smokeResponseWriter{header: http.Header{}}
	handler.ServeHTTP(rec, req)
	if rec.status != http.StatusOK {
		return fmt.Errorf("healthz status %d", rec.status)
	}
	return nil
}

type smokeResponseWriter struct {
	header http.Header
	status int
}

func (w *smokeResponseWriter) Header() http.Header {
	return w.header
}

func (w *smokeResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return len(data), nil
}

func (w *smokeResponseWriter) WriteHeader(status int) {
	w.status = status
}
