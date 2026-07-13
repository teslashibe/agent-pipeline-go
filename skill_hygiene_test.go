package pipeline

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func readSkillArtifact(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestNewRunScaffoldersUseVerifiedWatchdog(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		".claude/skills/agent-pipeline/scripts/new-run.sh",
		".claude/skills/agent-pipeline/scripts/new-run-fable.sh",
	} {
		path := path
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			content := readSkillArtifact(t, path)
			for _, required := range []string{
				"AGENT_PIPELINE_SOURCE_DIR",
				"go build -o \"$STACK\" ./cmd/agent-stack",
				"go build -o \"$WORKER\" ./cmd/agent-mcp-worker",
				"supervise -h",
				"supervise --respawn",
			} {
				if !strings.Contains(content, required) {
					t.Errorf("%s missing resilient-launch contract %q", path, required)
				}
			}
		})
	}
}

func TestPollUsesHeartbeatAsLivenessContract(t *testing.T) {
	t.Parallel()
	content := readSkillArtifact(t, ".claude/skills/agent-pipeline/scripts/poll.sh")
	for _, required := range []string{
		"heartbeat_age_seconds",
		"heartbeat_stale_after_seconds",
		"heartbeat_stale",
		"STALE HEARTBEAT",
		"heartbeat unknown",
		"diagnostic only; heartbeat is authoritative",
	} {
		if !strings.Contains(content, required) {
			t.Errorf("poll script missing heartbeat contract %q", required)
		}
	}
	if strings.Contains(strings.ToLower(content), "pkill") {
		t.Fatal("poll script must not recommend process-wide termination")
	}
	if strings.Contains(content, "SUPERVISOR DEAD") {
		t.Fatal("poll script must not infer supervisor death from process lookup")
	}
}

func TestPipelineSkillMirrorsStayAligned(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"agent-pipeline-supervisor", "monitor-pipeline"} {
		claudePath := filepath.Join(".claude", "skills", name, "SKILL.md")
		cursorPath := filepath.Join(".cursor", "skills", name, "SKILL.md")
		claude := readSkillArtifact(t, claudePath)
		cursor := readSkillArtifact(t, cursorPath)
		if claude != cursor {
			t.Errorf("skill mirrors differ: %s and %s", claudePath, cursorPath)
		}
		if strings.Contains(strings.ToLower(claude), "pkill") {
			t.Errorf("%s must not document process-wide termination as recovery", claudePath)
		}
	}
}

func TestPipelineHappyPathArtifactsAvoidProcessWideRecovery(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		".claude/skills/agent-pipeline/SKILL.md",
		".claude/skills/agent-pipeline/scripts/new-run.sh",
		".claude/skills/agent-pipeline/scripts/new-run-fable.sh",
		".claude/skills/agent-pipeline/scripts/poll.sh",
		".claude/skills/agent-pipeline-supervisor/SKILL.md",
		".claude/skills/monitor-pipeline/SKILL.md",
		".cursor/skills/agent-pipeline-supervisor/SKILL.md",
		".cursor/skills/monitor-pipeline/SKILL.md",
	} {
		content := strings.ToLower(readSkillArtifact(t, path))
		if strings.Contains(content, "pkill") {
			t.Errorf("%s must not recommend process-wide termination", path)
		}
	}
}

func TestPipelineSkillDocumentsCodexMirrorTemplate(t *testing.T) {
	t.Parallel()
	content := readSkillArtifact(t, ".claude/skills/agent-pipeline/SKILL.md")
	for _, required := range []string{
		"sol / terra",
		"CODEX_HOME",
		"AGENT_DEFAULT_PROVIDER=codex",
		"AGENT_AUTO_COMMIT_PROVIDER_CHANGES=true",
		"Pass `-provider codex` explicitly",
	} {
		if !strings.Contains(content, required) {
			t.Errorf("Codex mirror template missing %q", required)
		}
	}
}

func TestPipelineSkillScriptsHaveValidBashSyntax(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		".claude/skills/agent-pipeline/scripts/new-run.sh",
		".claude/skills/agent-pipeline/scripts/new-run-fable.sh",
		".claude/skills/agent-pipeline/scripts/poll.sh",
	} {
		path := path
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("bash", "-n", path)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("bash -n %s: %v: %s", path, err, stderr.String())
			}
		})
	}
}
