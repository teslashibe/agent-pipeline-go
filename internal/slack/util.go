package slack

import "strings"

// firstNonEmpty returns the first non-empty string, mirroring the core
// pipeline helper so the transport package stays self-contained.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// nonEmptyStrings returns the trimmed, non-empty inputs preserving order,
// mirroring the core pipeline helper.
func nonEmptyStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}
