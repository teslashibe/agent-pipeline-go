package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func main() {
	log.SetPrefix("agent-mcp-worker: ")
	pipelineID := flag.String("pipeline", "", "pipeline ID to run or resume")
	pipelineIDLong := flag.String("pipeline-id", "", "pipeline ID to run or resume")
	resume := flag.Bool("resume", false, "resume an existing pipeline")
	flag.Parse()

	if *pipelineID == "" {
		*pipelineID = *pipelineIDLong
	}
	if *pipelineID == "" {
		log.Fatal("-pipeline is required")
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
