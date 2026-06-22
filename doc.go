// Package pipeline runs a provider-agnostic autonomous development pipeline
// (plan -> code -> review/fix -> PR) that drives any coding-agent CLI
// (Claude Code, Codex, Gemini, OpenCode) through the codegen-go Agent
// interface.
//
// The package owns worktree setup, GitHub issue/PR operations, disk-backed
// pipeline state, provider selection, and review/fix orchestration.
package pipeline
