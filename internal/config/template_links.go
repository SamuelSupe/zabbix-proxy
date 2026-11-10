package config

import "fmt"

type TemplateLinkConflict struct{ Host, Template, Other, Key string }

func (e *TemplateLinkConflict) Error() string {
	if e.Key != "" {
		return fmt.Sprintf("host %s: key %s is inherited from templates %s and %s", e.Host, e.Key, e.Other, e.Template)
	}
	return fmt.Sprintf("host %s: template %s is linked more than once", e.Host, e.Template)
}

// Zabbix rejects multiple inheritance paths to one template, even if the
// duplicated ancestor currently has no items. Local explicit item overrides
// are handled later by the configuration merge and are not template links.
func (c *Config) validateTemplateLinks(h Host) error {
	catalog := map[string]Template{}
	for _, template := range c.Templates {
		catalog[template.Name] = template
	}
	seen, visiting := map[string]bool{}, map[string]bool{}
	keys := map[string]string{}
	var visit func(string) error
	visit = func(name string) error {
		if visiting[name] {
			return fmt.Errorf("host %s: template cycle %s", h.Name, name)
		}
		if seen[name] {
			return &TemplateLinkConflict{Host: h.Name, Template: name}
		}
		template, exists := catalog[name]
		if !exists {
			return fmt.Errorf("host %s: missing template %s", h.Name, name)
		}
		seen[name], visiting[name] = true, true
		for _, parent := range template.Templates {
			if err := visit(parent); err != nil {
				return err
			}
		}
		for _, item := range template.Items {
			if prior, exists := keys[item.Key]; exists {
				return &TemplateLinkConflict{Host: h.Name, Template: name, Other: prior, Key: item.Key}
			}
			keys[item.Key] = name
		}
		delete(visiting, name)
		return nil
	}
	for _, name := range h.Templates {
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}
