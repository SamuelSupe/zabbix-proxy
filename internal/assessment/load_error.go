package assessment

import (
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"

	"zabbix-proxy/internal/config"
)

var sourceLine = regexp.MustCompile(`line ([0-9]+)`)
var unknownField = regexp.MustCompile(`unknown field ([A-Za-z0-9_.-]+)`)

func loadDiagnostic(path string, err error) config.Diagnostic {
	d := config.Diagnostic{Severity: "error", Code: "source_load", Location: &config.Location{Source: config.Source{Kind: "local", Name: path}}, Message: "Cannot load configuration source.", Action: "Check source syntax, field names, types and file permissions, then regenerate the report."}
	var file *os.PathError
	if errors.As(err, &file) {
		d.Location.Source.Name = file.Path
		d.Message = "Cannot read configuration source (" + file.Op + "): " + file.Err.Error() + "."
		return d
	}
	if match := sourceLine.FindStringSubmatch(err.Error()); len(match) == 2 {
		d.Location.Line, _ = strconv.Atoi(match[1])
	}
	if match := unknownField.FindStringSubmatch(err.Error()); len(match) == 2 {
		d.Message = "Unknown configuration field: " + match[1]
	} else if strings.Contains(err.Error(), "cannot unmarshal") {
		d.Message = "Configuration field has an incompatible value type."
	} else if strings.Contains(err.Error(), "changed during") {
		d.Message = "Configuration source changed while the candidate was prepared; retry."
	}
	return d
}
