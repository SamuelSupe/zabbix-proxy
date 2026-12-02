package config

import (
	"errors"
	"fmt"
)

// ReviewImport enumerates independent object conversion failures instead of
// stopping a migration report at the first rejected item or trigger.
func ReviewImport(path string) []Diagnostic {
	b, err := ReadSourceFile(path)
	if err != nil {
		return importReadIssue(path, err)
	}
	return ReviewImportBytes(path, b)
}

func importReadIssue(path string, err error) []Diagnostic {
	return []Diagnostic{{Severity: "error", Code: "source_read", Location: &Location{Source: Source{Kind: "import", Name: path}}, Message: "Cannot read import file: " + err.Error(), Action: "Check the path and service account permissions."}}
}

// ReviewImportBytes reviews the same bytes used to identify the import source.
func ReviewImportBytes(path string, b []byte) []Diagnostic {
	x, err := decodeExport(b)
	if err != nil {
		var audit *importAuditError
		if errors.As(err, &audit) {
			source := Source{Kind: "import", Name: path, Version: x.Version, Format: exportFormat(b), Digest: digest(b)}
			for i := range audit.Issues {
				if source.Format == "xml" {
					audit.Issues[i].Location.Line = 0
				}
				audit.Issues[i].Location.Source = source
			}
			return audit.Issues
		}
		return []Diagnostic{{Severity: "error", Code: "source_parse", Location: &Location{Source: Source{Kind: "import", Name: path}}, Message: err.Error(), Action: "Correct the exported document syntax."}}
	}
	var issues []Diagnostic
	source := Source{Kind: "import", Name: path, Version: x.Version, Digest: digest(b), Format: exportFormat(b)}
	add := func(host, key, field string, m *Metadata, err error) {
		if err == nil {
			return
		}
		loc := &Location{Source: source}
		if m != nil {
			if refs := m.Fields[field]; len(refs) > 0 {
				v := refs[len(refs)-1]
				loc = &v
			}
		}
		issues = append(issues, Diagnostic{Severity: "error", Code: "unsupported_export", Host: host, Object: key, Location: loc, Message: err.Error(), Action: "Replace this operation with a supported equivalent or keep this object on Zabbix until its semantics are implemented."})
	}
	if x.Version != "6.0" && x.Version != "7.0" && x.Version != "7.4" {
		add("", "", "version", nil, fmt.Errorf("unsupported export version %s", x.Version))
	}
	hosts := append(append([]exportHost(nil), x.Hosts...), x.Templates...)
	for index, h := range hosts {
		host := h.Host
		if host == "" {
			host = h.Template
		}
		area, pos := "hosts", index
		if index >= len(x.Hosts) {
			area = "templates"
			pos = index - len(x.Hosts)
		}
		bindExport(&h, source, fmt.Sprintf("zabbix_export.%s[%d]", area, pos))
		var item func(exportItem)
		item = func(v exportItem) {
			one := v
			one.Steps = nil
			_, err := convertItem(one)
			add(host, v.Key, "type", v.Meta, err)
			for i := range v.Steps {
				one = v
				one.Type = "ZABBIX_ACTIVE"
				one.ValueType = "FLOAT"
				one.Steps = v.Steps[i : i+1]
				converted, err := convertItem(one)
				if err == nil && len(converted.Preprocessing) == 1 && !PreprocessingSupported(converted.Preprocessing[0].Type) {
					err = fmt.Errorf("preprocessing step %d: unsupported operation %s", i+1, converted.Preprocessing[0].Type)
				}
				add(host, v.Key, "preprocessing", v.Meta, err)
			}
			for _, tr := range append(append([]exportTrigger(nil), v.Triggers...), v.TriggerPrototypes...) {
				_, err := convertTrigger(tr)
				add(host, tr.Name, "expression", tr.Meta, err)
			}
			for _, prototype := range v.HostPrototypes {
				_, err := convertHost(prototype)
				add(host, v.Key, "host_prototypes", v.Meta, err)
			}
			for _, p := range v.Prototypes {
				item(p)
			}
		}
		for _, v := range append(h.Items, h.Rules...) {
			item(v)
		}
		for _, tr := range h.Triggers {
			_, err := convertTrigger(tr)
			add(host, tr.Name, "expression", tr.Meta, err)
		}
	}
	for i, tr := range x.Triggers {
		bind(tr.Meta, source, fmt.Sprintf("zabbix_export.triggers[%d]", i))
		_, err := convertTrigger(tr)
		add("", tr.Name, "expression", tr.Meta, err)
	}
	return issues
}

func readImportForReview(path string) (*Config, error) {
	source := Source{Kind: "import", Name: path}
	data, err := ReadSourceFile(path)
	if err != nil {
		return &Config{Files: map[string]string{path: ""}, Sources: []Source{source}, Diagnostics: importReadIssue(path, err)}, fmt.Errorf("configuration source unavailable during preparation: %w", err)
	}
	source.Digest = digest(data)
	files := map[string]string{path: source.Digest}
	part := &Config{Files: files}
	if err := part.importBytes(data, source); err != nil {
		issues := ReviewImportBytes(path, data)
		if len(issues) == 0 {
			issues = []Diagnostic{{Severity: "error", Code: "import_failed", Location: &Location{Source: source}, Message: err.Error(), Action: "Correct the import or remove it from imports."}}
		}
		if issues[0].Location != nil {
			source = issues[0].Location.Source
		}
		// Discard partially converted objects from a rejected export.
		return &Config{Files: files, Sources: []Source{source}, Diagnostics: issues}, nil
	}
	return part, nil
}
