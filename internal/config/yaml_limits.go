package config

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

const (
	maxSourceDepth = 64
	maxSourceNodes = 500_000
)

// Count the expanded tree, including alias edges. Reuse the cost of anchored
// subtrees so a large expansion can be rejected without walking every copy.
func validateYAMLNode(root *yaml.Node) error {
	type size struct{ nodes, depth int }
	visiting := map[*yaml.Node]bool{}
	anchors := map[*yaml.Node]size{}
	var walk func(*yaml.Node, int) (size, error)
	walk = func(n *yaml.Node, depth int) (size, error) {
		if n == nil {
			return size{}, fmt.Errorf("invalid YAML alias target")
		}
		if visiting[n] {
			return size{}, fmt.Errorf("line %d: cyclic YAML alias or node", n.Line)
		}
		if depth > maxSourceDepth {
			return size{}, fmt.Errorf("line %d: YAML nesting exceeds %d levels", n.Line, maxSourceDepth)
		}
		if cached, ok := anchors[n]; ok {
			if depth+cached.depth-1 > maxSourceDepth {
				return size{}, fmt.Errorf("line %d: YAML nesting exceeds %d levels", n.Line, maxSourceDepth)
			}
			return cached, nil
		}
		result := size{1, 1}
		add := func(child *yaml.Node) error {
			s, err := walk(child, depth+1)
			if err != nil {
				return err
			}
			result.nodes += s.nodes
			result.depth = max(result.depth, s.depth+1)
			if result.nodes > maxSourceNodes {
				return fmt.Errorf("line %d: YAML exceeds %d expanded nodes", n.Line, maxSourceNodes)
			}
			return nil
		}
		if n.Kind == yaml.AliasNode || len(n.Content) > 0 {
			visiting[n] = true
			if n.Kind == yaml.AliasNode {
				if err := add(n.Alias); err != nil {
					return size{}, err
				}
			} else {
				for _, child := range n.Content {
					if err := add(child); err != nil {
						return size{}, err
					}
				}
			}
			delete(visiting, n)
		}
		if n.Anchor != "" {
			anchors[n] = result
		}
		return result, nil
	}
	_, err := walk(root, 1)
	return err
}
