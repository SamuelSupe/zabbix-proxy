package config

import "strings"

func triggerReference(name, expression, recovery string) string {
	if name == "" && recovery == "" {
		return expression
	}
	return "\x00" + name + "\x00" + expression + "\x00" + recovery
}

// TriggerDependencyMatches preserves the exported name and recovery expression,
// which distinguish triggers that share the same problem expression.
func TriggerDependencyMatches(reference string, t Trigger) bool {
	if !strings.HasPrefix(reference, "\x00") {
		return t.Expression == reference
	}
	parts := strings.Split(reference, "\x00")
	return len(parts) == 4 && (parts[1] == "" || parts[1] == t.Name) && parts[2] == t.Expression && (parts[3] == "" || parts[3] == t.Recovery)
}
