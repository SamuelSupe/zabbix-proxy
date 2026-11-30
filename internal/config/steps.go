package config

import "strings"

const preprocessingKinds = "MULTIPLIER RTRIM LTRIM TRIM REGEX BOOL_TO_DECIMAL OCTAL_TO_DECIMAL HEX_TO_DECIMAL SIMPLE_CHANGE CHANGE_PER_SECOND JSONPATH XMLPATH VALIDATE_RANGE VALIDATE_REGEX VALIDATE_NOT_REGEX ERROR_FIELD_JSON ERROR_FIELD_XML ERROR_FIELD_REGEX DISCARD_UNCHANGED DISCARD_UNCHANGED_HEARTBEAT JAVASCRIPT REPLACE STR_REPLACE CSV_TO_JSON XML_TO_JSON PROMETHEUS_PATTERN PROMETHEUS_TO_JSON CHECK_NOT_SUPPORTED"

func canonicalStep(name string) string {
	switch name {
	case "MATCHES_REGEX":
		return "VALIDATE_REGEX"
	case "NOT_MATCHES_REGEX":
		return "VALIDATE_NOT_REGEX"
	case "CHECK_REGEX_ERROR":
		return "ERROR_FIELD_REGEX"
	}
	return name
}

func PreprocessingKinds() []string {
	return strings.Fields(preprocessingKinds + " SNMP_WALK_VALUE SNMP_WALK_TO_JSON SNMP_GET_VALUE")
}
func PreprocessingSupported(name string) bool {
	for _, kind := range PreprocessingKinds() {
		if name == kind {
			return true
		}
	}
	return false
}
