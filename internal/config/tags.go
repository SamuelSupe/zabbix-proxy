package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"gopkg.in/yaml.v3"
)

// Tags is a set of name/value pairs. Scalar values retain the existing local
// configuration shape; arrays represent multiple values for one name.
type Tags map[string][]string

func (t Tags) Add(name, value string) {
	if name != "" && !t.Has(name, value) {
		t[name] = append(t[name], value)
		sort.Strings(t[name])
	}
}
func (t Tags) Has(name, value string) bool {
	for _, v := range t[name] {
		if v == value {
			return true
		}
	}
	return false
}
func MergeTags(sets ...Tags) Tags {
	out := Tags{}
	for _, set := range sets {
		for name, values := range set {
			for _, value := range values {
				out.Add(name, value)
			}
		}
	}
	return out
}
func (t Tags) Expand(expand func(string) (string, error)) (Tags, error) {
	out := Tags{}
	for name, values := range t {
		key, err := expand(name)
		if err != nil {
			return nil, err
		}
		if key == "" {
			continue
		}
		for _, value := range values {
			v, err := expand(value)
			if err != nil {
				return nil, err
			}
			out.Add(key, v)
		}
	}
	return out, nil
}
func (t Tags) fields() map[string]any {
	out := map[string]any{}
	for name, values := range t {
		if len(values) == 1 {
			out[name] = values[0]
		} else {
			out[name] = values
		}
	}
	return out
}
func (t Tags) MarshalJSON() ([]byte, error) {
	if _, bad := t[""]; bad {
		return nil, fmt.Errorf("tag name must not be empty")
	}
	return json.Marshal(t.fields())
}
func (t Tags) MarshalYAML() (any, error) { return t.fields(), nil }
func (t *Tags) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		*t = nil
		return nil
	}
	out := Tags{}
	if len(b) > 0 && b[0] == '[' {
		var pairs []Tag
		if err := json.Unmarshal(b, &pairs); err != nil {
			return err
		}
		for _, pair := range pairs {
			if pair.Tag == "" {
				return fmt.Errorf("tag name must not be empty")
			}
			out.Add(pair.Tag, pair.Value)
		}
	} else {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			return err
		}
		for name, raw := range fields {
			if name == "" {
				return fmt.Errorf("tag name must not be empty")
			}
			var value string
			if json.Unmarshal(raw, &value) == nil {
				out.Add(name, value)
				continue
			}
			var values []string
			if err := json.Unmarshal(raw, &values); err != nil {
				return fmt.Errorf("tag values must be strings or string arrays")
			}
			for _, value := range values {
				out.Add(name, value)
			}
		}
	}
	*t = out
	return nil
}
func (t *Tags) UnmarshalYAML(n *yaml.Node) error {
	if n.Tag == "!!null" {
		*t = nil
		return nil
	}
	out := Tags{}
	if n.Kind == yaml.SequenceNode {
		var pairs []Tag
		if err := n.Decode(&pairs); err != nil {
			return err
		}
		for _, pair := range pairs {
			if pair.Tag == "" {
				return fmt.Errorf("tag name must not be empty")
			}
			out.Add(pair.Tag, pair.Value)
		}
	} else if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			name, value := n.Content[i].Value, n.Content[i+1]
			if name == "" {
				return fmt.Errorf("tag name must not be empty")
			}
			if _, exists := out[name]; exists {
				return fmt.Errorf("duplicate tag name in mapping; use a value array")
			}
			switch value.Kind {
			case yaml.ScalarNode:
				out.Add(name, value.Value)
			case yaml.SequenceNode:
				for _, v := range value.Content {
					if v.Kind != yaml.ScalarNode {
						return fmt.Errorf("tag values must be strings")
					}
					out.Add(name, v.Value)
				}
			default:
				return fmt.Errorf("tag values must be strings or string arrays")
			}
		}
	} else {
		return fmt.Errorf("tags must be a mapping or name/value sequence")
	}
	*t = out
	return nil
}

// DataWay tags have one string per name. Multi-value sets use canonical JSON,
// preserving every value without creating a different metric tag for each pair.
func (t Tags) PointTags() map[string]string {
	out := map[string]string{}
	for name, values := range t {
		if len(values) == 1 {
			out[name] = values[0]
		} else if len(values) > 1 {
			b, _ := json.Marshal(values)
			out[name] = string(b)
		}
	}
	return out
}
