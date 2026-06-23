package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

var (
	slackSecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]+`),
		regexp.MustCompile(`gh[pousr]_[A-Za-z0-9_]+`),
		regexp.MustCompile(`github_pat_[A-Za-z0-9_]+`),
		regexp.MustCompile(`(?i)(slack signing secret|signing_secret|bot_token|github_token|gh_token|codex_access_token|authorization)[=: ]+[^,\s"]+`),
	}
)

func slackLogger(logger *slog.Logger) *slog.Logger {
	if logger != nil {
		return logger
	}
	return slog.Default()
}

func slackLogAttrs(attrs ...slog.Attr) []any {
	out := make([]any, 0, len(attrs))
	for _, attr := range attrs {
		out = append(out, redactSlackLogAttr(attr))
	}
	return out
}

func redactSlackLogAttr(attr slog.Attr) slog.Attr {
	attr.Value = attr.Value.Resolve()
	switch attr.Value.Kind() {
	case slog.KindString:
		attr.Value = slog.StringValue(redactSlackSecrets(attr.Value.String()))
	case slog.KindAny:
		attr.Value = slog.StringValue(redactSlackSecrets(fmt.Sprint(attr.Value.Any())))
	case slog.KindGroup:
		children := attr.Value.Group()
		for i := range children {
			children[i] = redactSlackLogAttr(children[i])
		}
		attr.Value = slog.GroupValue(children...)
	}
	return attr
}

func redactSlackSecrets(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return value
	}
	for _, pattern := range slackSecretPatterns {
		value = pattern.ReplaceAllString(value, "[REDACTED]")
	}
	return value
}

func slackLogInfo(ctx context.Context, logger *slog.Logger, msg string, attrs ...slog.Attr) {
	slackLogger(logger).InfoContext(ctx, msg, slackLogAttrs(attrs...)...)
}

func slackLogError(ctx context.Context, logger *slog.Logger, msg string, attrs ...slog.Attr) {
	slackLogger(logger).ErrorContext(ctx, msg, slackLogAttrs(attrs...)...)
}
