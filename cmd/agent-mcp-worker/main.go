// Command agent-mcp-worker is a detached subprocess that runs one pipeline to
// completion. It is spawned by the agent-mcp MCP server (not invoked directly
// by users) and survives MCP server restarts.
//
// Usage:
//
//	agent-mcp-worker -pipeline <pipeline_id> [-resume]
//
// The worker reads the pipeline config from
// <AGENT_STATE_DIR>/<pipeline_id>.config.json and writes state to
// <state_dir>/<pipeline_id>.json on every transition. It runs as its own
// process group so a SIGTERM to the group kills the worker and any child
// agent/git/gh subprocesses it spawned.
//
// Provider binary overrides: if any AGENT_*_BIN points at an absolute path, the
// worker prepends that binary's directory to PATH so codegen-go (which resolves
// bare binary names on PATH) picks up the override — this is how the claude
// provider honours AGENT_CLAUDE_BIN. The codex/gemini/opencode providers also
// receive the override directly as their GenericCLI command.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func main() {
	log.SetOutput(os.Stderr)

	var pipelineID string
	var resume bool
	flag.StringVar(&pipelineID, "pipeline", "", "pipeline ID to run (required)")
	flag.BoolVar(&resume, "resume", false, "resume a paused/failed pipeline instead of starting fresh")
	flag.Parse()
	if pipelineID == "" {
		fmt.Fprintln(os.Stderr, "agent-mcp-worker: -pipeline is required")
		os.Exit(2)
	}

	prependBinOverridesToPath()

	// Detach into our own process group so we survive the parent MCP server
	// exiting, and so SIGTERM to the group reaps our children.
	if err := syscall.Setpgid(0, 0); err != nil {
		log.Printf("worker: setpgid: %v", err)
	}

	disk := pipeline.NewDiskStore()
	if err := disk.EnsureDir(); err != nil {
		fmt.Fprintf(os.Stderr, "worker: ensure state dir: %v\n", err)
		os.Exit(1)
	}

	gh := pipeline.NewGH("")
	workerPID := os.Getpid()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Catch SIGTERM/SIGINT -> cancel the pipeline (which kills in-flight agent).
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
		for range sigCh {
			log.Printf("worker %s: received signal, cancelling pipeline", pipelineID)
			cancel()
			time.Sleep(2 * time.Second)
			os.Exit(0)
		}
	}()

	var final *pipeline.PipelineState
	var err error
	if resume {
		log.Printf("worker: resuming pipeline %s", pipelineID)
		final, err = pipeline.ResumePipeline(ctx, gh, disk, pipelineID, workerPID)
	} else {
		cfg, cerr := disk.ReadConfig(pipelineID)
		if cerr != nil {
			fmt.Fprintf(os.Stderr, "worker: read config for %s: %v\n", pipelineID, cerr)
			os.Exit(1)
		}
		final, err = pipeline.RunPipelineDetached(ctx, gh, *cfg, disk, workerPID)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "worker: pipeline %s failed to start: %v\n", pipelineID, err)
		os.Exit(1)
	}
	log.Printf("worker: pipeline %s ended with status=%s", pipelineID, final.Status)
	switch final.Status {
	case "completed":
		os.Exit(0)
	case "cancelled", "paused":
		os.Exit(0) // paused is not an error; the pipeline can be resumed
	default:
		os.Exit(1)
	}
}

// prependBinOverridesToPath honours AGENT_*_BIN absolute-path overrides by
// prepending each binary's directory to PATH, so codegen-go resolves the
// overridden binary by its bare name.
func prependBinOverridesToPath() {
	dirs := pipeline.ProviderBinOverrides()
	if len(dirs) == 0 {
		return
	}
	cur := os.Getenv("PATH")
	parts := append(dirs, cur)
	_ = os.Setenv("PATH", strings.Join(parts, string(os.PathListSeparator)))
}
