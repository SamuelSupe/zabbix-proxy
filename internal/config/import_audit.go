package config

import (
	"fmt"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

type importAuditError struct{ Issues []Diagnostic }

func (e *importAuditError) Error() string {
	details := make([]string, 0, len(e.Issues))
	for _, d := range e.Issues {
		details = append(details, d.Location.Path+": "+d.Message)
	}
	return strings.Join(details, "; ")
}

// Presentation-only export metadata has no collection or calculation semantics.
// Every other unmodelled field is an error, including fields added by future versions.
func exportMetadata(t reflect.Type, key string) bool {
	if key == "uuid" || key == "description" {
		return true
	}
	switch t.Name() {
	case "export":
		switch key {
		case "date", "groups", "template_groups", "host_groups", "graphs", "maps", "images", "media_types", "screens", "value_maps":
			return true
		}
	case "exportHost":
		switch key {
		case "vendor", "dashboards", "screens", "graphs", "wizard_ready", "readme":
			return true
		}
	case "exportMacro":
		return key == "config"
	case "exportItem":
		return key == "applications" || key == "graph_prototypes"
	case "exportTrigger":
		switch key {
		case "opdata", "url", "url_name", "comments":
			return true
		}
	case "exportInterface":
		return key == "interfaceid"
	}
	return false
}
func auditExport(n *yaml.Node, t reflect.Type, path, host, object string, depth int, visits *int) []Diagnostic {
	if n == nil {
		return nil
	}
	*visits++
	if *visits > maxSourceNodes+1 {
		return nil
	}
	if depth > maxSourceDepth || *visits > maxSourceNodes {
		return []Diagnostic{{Severity: "error", Code: "export_complexity", Host: host, Object: object, Location: &Location{Path: path, Line: n.Line}, Message: "Export exceeds the maximum nesting or expanded node count."}}
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return nil
		}
		return auditExport(n.Content[0], t, path, host, object, depth+1, visits)
	}
	if n.Kind == yaml.AliasNode {
		return auditExport(n.Alias, t, path, host, object, depth+1, visits)
	}
	if t.Kind() == reflect.Slice && n.Kind == yaml.SequenceNode {
		var out []Diagnostic
		for i, c := range n.Content {
			p := fmt.Sprintf("%s[%d]", path, i)
			out = append(out, auditExport(c, t.Elem(), p, host, object, depth+1, visits)...)
		}
		return out
	}
	if t.Kind() != reflect.Struct || n.Kind != yaml.MappingNode {
		return nil
	}
	fields := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		key := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if key != "-" && key != "" {
			fields[key] = f.Type
		}
	}
	for i := 0; i < len(n.Content); i += 2 {
		key, v := n.Content[i].Value, n.Content[i+1].Value
		if key == "host" || key == "template" {
			host = v
		}
		if key == "key" {
			object = v
		}
	}
	var out []Diagnostic
	for i := 0; i < len(n.Content); i += 2 {
		key, child := n.Content[i].Value, n.Content[i+1]
		p := key
		if path != "" {
			p = path + "." + key
		}
		if key == "<<" {
			if child.Kind == yaml.SequenceNode {
				for _, alias := range child.Content {
					out = append(out, auditExport(alias, t, path, host, object, depth+1, visits)...)
				}
			} else {
				out = append(out, auditExport(child, t, path, host, object, depth+1, visits)...)
			}
			continue
		}
		field, ok := fields[key]
		// Export flattens actions that the API represents as nested op* objects.
		if t == reflect.TypeOf(OverrideOperation{}) && !ok {
			if alias := flatExportAction(key); alias != "" {
				field, ok = fields[alias]
			}
		}
		if ok {
			out = append(out, auditExport(child, field, p, host, object, depth+1, visits)...)
			continue
		}
		if exportMetadata(t, key) {
			continue
		}
		out = append(out, unsupportedExportField(key, p, host, object, n.Content[i].Line))
	}
	return out
}

func unsupportedExportField(key, path, host, object string, line int) Diagnostic {
	return Diagnostic{Severity: "error", Code: "unsupported_export_field", Host: host, Object: object, Location: &Location{Path: path, Line: line}, Message: "Unmodelled execution field " + key + "; it will not be silently discarded.", Action: "Implement or explicitly resolve this field before applying the import."}
}

func flatExportAction(key string) string {
	switch key {
	case "status":
		return "opstatus"
	case "discover":
		return "opdiscover"
	case "delay":
		return "opperiod"
	case "history":
		return "ophistory"
	case "severity":
		return "opseverity"
	case "trends":
		return "optrends"
	case "tags":
		return "optag"
	case "templates":
		return "optemplate"
	case "inventory_mode":
		return "opinventory"
	}
	return ""
}
