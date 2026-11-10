package config

import (
	"fmt"
	"strconv"
)

// Template distance wins first. Numeric API template IDs break equal-distance
// ties; exports without those IDs require an explicit override for conflicting values.
func (c *Config) inheritedMacros(h Host) (map[string]string, error) {
	type candidate struct {
		depth  int
		values map[string]string
	}
	candidates := map[string]candidate{}
	templates := map[string]Template{}
	for _, t := range c.Templates {
		templates[t.Name] = t
	}
	type link struct {
		name  string
		depth int
	}
	var queue []link
	for _, name := range h.Templates {
		queue = append(queue, link{name, 0})
	}
	visited := map[string]int{}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if depth, ok := visited[current.name]; ok && depth <= current.depth {
			continue
		}
		visited[current.name] = current.depth
		t, ok := templates[current.name]
		if !ok {
			return nil, fmt.Errorf("host %s: missing template %s", h.Name, current.name)
		}
		for key, value := range t.Macros {
			previous, ok := candidates[key]
			if !ok || current.depth < previous.depth {
				previous = candidate{current.depth, map[string]string{}}
			}
			if current.depth == previous.depth {
				previous.values[t.Name] = value
				candidates[key] = previous
			}
		}
		for _, name := range t.Templates {
			queue = append(queue, link{name, current.depth + 1})
		}
	}
	result := map[string]string{}
	for key, candidate := range candidates {
		if _, local := h.Macros[key]; local {
			continue
		}
		value, first, same := "", true, true
		for _, v := range candidate.values {
			if first {
				value = v
				first = false
			} else if value != v {
				same = false
			}
		}
		if !same {
			var lowest uint64
			ids := map[uint64]string{}
			for name, v := range candidate.values {
				id, err := strconv.ParseUint(templates[name].SourceID, 10, 64)
				prior, exists := ids[id]
				if err != nil || id == 0 || exists && prior != v {
					return nil, fmt.Errorf("host %s macro %s: linked templates at the same distance define conflicting values without unambiguous source IDs; supply a host override", h.Name, key)
				}
				ids[id] = v
				if lowest == 0 || id < lowest {
					lowest = id
					value = v
				}
			}
		}
		result[key] = value
	}
	return result, nil
}
