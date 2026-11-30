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

// ExpandTriggerExpressions applies the same quoting rules to a trigger and to
// dependency references, so a prototype still matches its referenced trigger.
func ExpandTriggerExpressions(t *Trigger, expand func(string) (string, error)) error {
	var err error
	for _, field := range []*string{&t.Expression, &t.Recovery} {
		*field, err = expandExpressionMacros(*field, expand)
		if err != nil {
			return err
		}
	}
	for i, reference := range t.Dependencies {
		parts := strings.Split(reference, "\x00")
		if len(parts) == 4 && parts[0] == "" {
			parts[1], err = expand(parts[1])
			if err != nil {
				return err
			}
			for j := 2; j < 4; j++ {
				parts[j], err = expandExpressionMacros(parts[j], expand)
				if err != nil {
					return err
				}
			}
			t.Dependencies[i] = strings.Join(parts, "\x00")
		} else {
			t.Dependencies[i], err = expandExpressionMacros(reference, expand)
			if err != nil {
				return err
			}
		}
	}
	return nil
}
