package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func main() {
	log.SetPrefix("agent-mcp-worker: ")
	pipelineID := flag.String("pipeline", "", "pipeline ID to run or resume")
	pipelineIDLong := flag.String("pipeline-id", "", "pipeline ID to run or resume")
	orchestrationID := flag.String("orchestration", "", "intake ID for a parent orchestration run")
	resume := flag.Bool("resume", false, "resume an existing pipeline")
	flag.Parse()

	if *pipelineID == "" {
		*pipelineID = *pipelineIDLong
	}
	if *pipelineID == "" && *orchestrationID == "" {
		log.Fatal("-pipeline or -orchestration is required")
	}
	setupWorkerProcessGroup()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
		for range sigCh {
			log.Printf("worker %s received signal, cancelling pipeline", *pipelineID)
			cancel()
			time.Sleep(2 * time.Second)
			os.Exit(0)
		}
	}()

	disk := pipeline.NewDiskStore()
	if err := disk.EnsureDir(); err != nil {
		log.Fatalf("ensure state dir: %v", err)
	}
	configureSlackEventSink(disk)
	if strings.TrimSpace(*orchestrationID) != "" {
		if err := runOrchestrationWorker(ctx, *orchestrationID, disk); err != nil {
			log.Fatalf("run orchestration %s: %v", *orchestrationID, err)
		}
		return
	}
	gh := pipeline.NewGH("")
	workerPID := os.Getpid()

	var final *pipeline.PipelineState
	var err error
	if *resume {
		final, err = pipeline.ResumePipeline(ctx, gh, disk, *pipelineID, workerPID)
	} else {
		var cfg *pipeline.PipelineConfig
		cfg, err = disk.ReadConfig(*pipelineID)
		if err == nil {
			final, err = pipeline.RunPipelineDetached(ctx, gh, *cfg, disk, workerPID)
		}
	}
	if err != nil {
		log.Fatalf("run pipeline %s: %v", *pipelineID, err)
	}
	log.Printf("pipeline %s ended with status=%s", *pipelineID, final.Status)
	switch final.Status {
	case "completed", "cancelled", "paused":
		os.Exit(0)
	default:
		os.Exit(1)
	}
}

func configureSlackEventSink(disk *pipeline.DiskStore) {
	cfg, err := pipeline.LoadSlackServerConfigFromEnv()
	if err != nil || strings.TrimSpace(cfg.BotToken) == "" {
		return
	}
	pipeline.SetPipelineEventSink(pipeline.SlackPipelineEventSink{
		Client: pipeline.SlackWebClient{
			BotToken:     cfg.BotToken,
			PublicURL:    cfg.PublicURL,
			Presentation: cfg.Presentation,
		},
		Store:        disk,
		Presentation: cfg.Presentation,
	})
}

func runOrchestrationWorker(ctx context.Context, intakeID string, disk *pipeline.DiskStore) error {
	intakeStore := pipeline.NewIntakeDiskStore()
	service := pipeline.OrchestrationService{
		Store:         intakeStore,
		PipelineStore: disk,
		Starter: pipeline.PipelineStarterFunc(func(_ context.Context, cfg pipeline.PipelineConfig) (string, error) {
			if strings.TrimSpace(cfg.PipelineID) == "" {
				cfg.PipelineID = fmt.Sprintf("agent-pipe-%s-%d-%d", cfg.Provider, cfg.IssueNumber, time.Now().UnixNano())
			}
			if err := disk.WriteConfig(cfg.PipelineID, cfg); err != nil {
				return "", err
			}
			if err := startChildWorker(cfg.PipelineID); err != nil {
				return "", err
			}
			return cfg.PipelineID, nil
		}),
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		state, ok := intakeStore.ReadState(intakeID)
		if !ok {
			return fmt.Errorf("intake state not found")
		}
		if _, err := service.Reconcile(ctx, state); err != nil {
			return err
		}
		if state.Orchestration == nil {
			return fmt.Errorf("intake state has no orchestration")
		}
		log.Printf("orchestration %s status=%s", intakeID, state.Orchestration.Status)
		switch state.Orchestration.Status {
		case pipeline.OrchestrationStatusCompleted:
			return nil
		case pipeline.OrchestrationStatusBlocked, pipeline.OrchestrationStatusFailed:
			return fmt.Errorf("orchestration blocked: %s", state.Orchestration.BlockingReason)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func startChildWorker(pipelineID string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "-pipeline", pipelineID)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start child worker: %w", err)
	}
	return cmd.Process.Release()
}

func setupWorkerProcessGroup() {
	if err := syscall.Setpgid(0, 0); err != nil {
		if isNonFatalSetpgidError(err) {
			debugf("setpgid unavailable in this launch environment; continuing without changing process group: %v", err)
			return
		}
		log.Printf("process-group setup failed; continuing, but cancellation may only signal this worker: %v", err)
	}
}

func isNonFatalSetpgidError(err error) bool {
	return errors.Is(err, syscall.EPERM)
}

func debugf(format string, args ...any) {
	if os.Getenv("AGENT_DEBUG") == "1" || os.Getenv("AGENT_DEBUG") == "true" {
		log.Printf(format, args...)
	}
}
