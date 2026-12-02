package config

import "strings"

// Record the provenance of displayable fields before compilation discards their
// expressions. A macro function can expose a substring of a credential that a
// later search for the entire credential would miss.
type secretFamilies map[string]bool

func inspectionSecrets(macros map[string]string, resolved map[string]bool) secretFamilies {
	var families secretFamilies
	for key := range macros {
		if resolved[key] || SensitiveMacroName(key) {
			name, _, _, err := macroParts(key)
			if err == nil {
				if families == nil {
					families = make(secretFamilies)
				}
				families[name] = true
			}
		}
	}
	return families
}

func (f secretFamilies) uses(text string) bool {
	for len(f) > 0 {
		_, tail, ok := strings.Cut(text, "{$")
		if !ok {
			return false
		}
		end := strings.IndexAny(tail, ":}")
		if end < 0 {
			return false
		}
		if f[tail[:end]] {
			return true
		}
		text = tail[end:]
	}
	return false
}

func (f secretFamilies) fields(pairs ...string) []string {
	if len(f) == 0 {
		return nil
	}
	var mask []string
	for i := 0; i < len(pairs); i += 2 {
		if f.uses(pairs[i+1]) {
			mask = append(mask, pairs[i])
		}
	}
	return mask
}

func (f secretFamilies) endpointFields(address, ip, dns string) []string {
	if f.uses(address) {
		return []string{"address", "ip", "dns"}
	}
	return f.fields("ip", ip, "dns", dns)
}
