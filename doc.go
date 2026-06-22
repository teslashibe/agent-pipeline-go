// Package pipeline runs a provider-agnostic autonomous development pipeline
// (plan -> code -> review/fix -> PR) that drives any coding-agent CLI
// (Claude Code, Codex, Gemini, OpenCode) through the codegen-go Agent
// interface.
//
// The single place that knows provider-specific permission semantics is
// BuildAgent, which maps a (provider, model, stage-mode) triple to a
// codegen.Agent plus the RunOptions that enforce read-only (plan/review) or
// write (code/fix) behaviour. The orchestrator additionally enforces read-only
// at the prompt level and never commits/pushes plan or review output.
//
// Side effects (git, gh, agent exec) sit behind small overridable function
// vars (agentBuilder, ghExec, authCmd) so the pipeline is testable without any
// real CLI or network — see *_test.go.
//
// The MCP server (cmd/agent-mcp) exposes the pipeline as provider-neutral tools;
// the detached worker (cmd/agent-mcp-worker) runs a pipeline to completion with
// disk-backed state and resume.
package pipeline
