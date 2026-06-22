package pipeline

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Rule is a parsed .mdc Cursor rule file.
type Rule struct {
	Name        string
	Description string
	AlwaysApply bool
	Globs       []string
	Content     string
}

type mdcFrontmatter struct {
	Description string   `yaml:"description"`
	AlwaysApply bool     `yaml:"alwaysApply"`
	Globs       []string `yaml:"globs"`
}

// LoadRules reads all *.mdc files from dir.
func LoadRules(dir string) ([]Rule, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read rules dir %s: %w", dir, err)
	}
	var rules []Rule
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".mdc") {
			continue
		}
		r, err := parseRule(filepath.Join(dir, e.Name()))
		if err != nil {
			fmt.Fprintf(os.Stderr, "agent-pipeline-go: skip %s: %v\n", e.Name(), err)
			continue
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// AlwaysApplied returns only rules where AlwaysApply is true.
func AlwaysApplied(rules []Rule) []Rule {
	var out []Rule
	for _, r := range rules {
		if r.AlwaysApply {
			out = append(out, r)
		}
	}
	return out
}

// FormatPromptPreamble formats rules as a structured preamble block prepended
// to the prompt so the local agent honours the same conventions.
func FormatPromptPreamble(rules []Rule) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<!-- agent-pipeline:rules:start - injected from local .cursor/rules/ -->\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "\n## Rule: %s\n", r.Name)
		if r.Description != "" {
			fmt.Fprintf(&b, "> %s\n\n", r.Description)
		}
		b.WriteString(strings.TrimSpace(r.Content))
		b.WriteString("\n")
	}
	b.WriteString("\n<!-- agent-pipeline:rules:end -->\n\n")
	return b.String()
}

// InjectRules prepends always-applied rules from rulesDir into promptText.
func InjectRules(promptText, rulesDir string, includeAll bool) (string, error) {
	if rulesDir == "" {
		return promptText, nil
	}
	all, err := LoadRules(rulesDir)
	if err != nil {
		return promptText, err
	}
	active := all
	if !includeAll {
		active = AlwaysApplied(all)
	}
	if len(active) == 0 {
		return promptText, nil
	}
	return FormatPromptPreamble(active) + promptText, nil
}

func parseRule(path string) (Rule, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Rule{}, err
	}
	name := strings.TrimSuffix(filepath.Base(path), ".mdc")
	fm, body, err := splitFrontmatter(data)
	if err != nil {
		return Rule{Name: name, Content: string(data)}, nil
	}
	return Rule{
		Name:        name,
		Description: fm.Description,
		AlwaysApply: fm.AlwaysApply,
		Globs:       fm.Globs,
		Content:     body,
	}, nil
}

func splitFrontmatter(data []byte) (mdcFrontmatter, string, error) {
	const delim = "---"
	if !bytes.HasPrefix(data, []byte(delim)) {
		return mdcFrontmatter{}, string(data), fmt.Errorf("no frontmatter")
	}
	rest := data[len(delim):]
	if i := bytes.Index(rest, []byte("\n"+delim)); i >= 0 {
		yamlPart := rest[:i]
		body := rest[i+1+len(delim):]
		if len(body) > 0 && body[0] == '\n' {
			body = body[1:]
		}
		var fm mdcFrontmatter
		if err := yaml.Unmarshal(yamlPart, &fm); err != nil {
			return mdcFrontmatter{}, string(data), fmt.Errorf("parse frontmatter: %w", err)
		}
		return fm, string(body), nil
	}
	return mdcFrontmatter{}, string(data), fmt.Errorf("unclosed frontmatter block")
}
