package snmp

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type WalkValue struct{ OID, Type, Value string }

// Unquoted walk values can span lines and contain '='. Only a plausible OID
// starts another row. Net-SNMP also supports quoted octet-string indexes.
func walkOID(token string) (string, error) {
	token = strings.TrimSpace(token)
	if len(token) == 0 || len(token) > 4096 {
		return "", fmt.Errorf("invalid SNMP walk OID")
	}
	var quote byte
	for i := 0; i < len(token); i++ {
		c := token[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else if c == '\\' {
				i++
			}
			continue
		}
		switch {
		case (c == '"' || c == '\'') && i > 0 && token[i-1] == '.':
			quote = c
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '.', c == ':', c == '-', c == '_':
		default:
			return "", fmt.Errorf("invalid SNMP walk OID")
		}
	}
	if quote != 0 {
		return "", fmt.Errorf("invalid SNMP walk OID")
	}
	return resolveOID(token, mibsEnabled)
}

func ParseWalk(text string) ([]WalkValue, error) {
	var values []WalkValue
	var nextOID string
	for text != "" {
		text = strings.TrimLeft(text, "\r\n")
		if text == "" {
			break
		}
		at := strings.IndexByte(text, '=')
		if at < 1 {
			return nil, fmt.Errorf("invalid SNMP walk OID/value separator")
		}
		oid := nextOID
		nextOID = ""
		if oid == "" {
			var err error
			oid, err = walkOID(text[:at])
			if err != nil {
				return nil, err
			}
		}
		text = strings.TrimLeft(text[at+1:], " ")
		value := WalkValue{OID: oid}
		if strings.HasPrefix(text, "No more variables") {
			if i := strings.IndexByte(text, '\n'); i >= 0 {
				text = text[i+1:]
				continue
			}
			break
		}
		if strings.HasPrefix(text, "No Such") {
			return nil, fmt.Errorf("SNMP walk contains a missing object")
		}
		if colon := strings.IndexByte(text, ':'); colon >= 0 && strings.IndexAny(text[:colon], "\r\n=") < 0 {
			value.Type = strings.TrimSpace(text[:colon])
			text = strings.TrimLeft(text[colon+1:], " ")
			if value.Type == "Opaque" {
				if colon := strings.IndexByte(text, ':'); colon > 0 && colon < 12 {
					value.Type = strings.TrimSpace(text[:colon])
					text = strings.TrimLeft(text[colon+1:], " ")
				}
			}
		}
		if strings.HasPrefix(text, "\"") {
			var out strings.Builder
			closed := false
			i := 1
			for ; i < len(text); i++ {
				if text[i] == '"' {
					i++
					closed = true
					break
				}
				if text[i] == '\\' {
					i++
					if i >= len(text) {
						break
					}
				}
				out.WriteByte(text[i])
			}
			if !closed {
				return nil, fmt.Errorf("unterminated SNMP string")
			}
			value.Value = out.String()
			text = text[i:]
			if strings.TrimLeft(text, " \r") != "" && !strings.HasPrefix(strings.TrimLeft(text, " \r"), "\n") {
				return nil, fmt.Errorf("invalid data after SNMP string")
			}
			text = strings.TrimLeft(text, " \r\n")
		} else {
			end := len(text)
			for i := 0; i < len(text); i++ {
				if text[i] == '\n' {
					next, _, _ := strings.Cut(text[i+1:], "\n")
					if oid, _, ok := strings.Cut(next, "="); ok {
						if resolved, err := walkOID(oid); err == nil {
							nextOID = resolved
							end = i
							break
						}
					}
				}
			}
			value.Value = strings.TrimRight(text[:end], " \r\n")
			text = text[end:]
			if value.Type == "Hex-STRING" || value.Type == "BITS" {
				value.Value = strings.ReplaceAll(strings.ReplaceAll(value.Value, "\n", ""), "\r", "")
			}
			if value.Type == "" && value.Value == "NULL" {
				value.Value = "NULL"
			}
		}
		values = append(values, value)
		if len(values) > 100000 {
			return nil, fmt.Errorf("SNMP walk row limit exceeded")
		}
	}
	return values, nil
}

func formatValue(value, kind, format string) (string, error) {
	if kind == "Hex-STRING" && (format == "1" || format == "2" || format == "3") || kind == "BITS" && format == "3" {
		compact := strings.ReplaceAll(value, " ", "")
		if format == "3" {
			if len(compact)%2 != 0 {
				return "", fmt.Errorf("invalid SNMP BITS")
			}
			if len(compact) > 16 {
				compact = compact[:16]
			}
		}
		data, err := hex.DecodeString(compact)
		if err != nil {
			return "", fmt.Errorf("invalid hexadecimal SNMP value")
		}
		switch format {
		case "1":
			if len(data) == 0 {
				return "", fmt.Errorf("empty hexadecimal UTF-8 value")
			}
			if i := bytes.IndexByte(data, 0); i >= 0 {
				data = data[:i]
			}
			return strings.ToValidUTF8(string(data), "?"), nil
		case "2":
			parts := strings.Fields(value)
			if len(parts) == 0 {
				return "", fmt.Errorf("invalid hexadecimal MAC value")
			}
			for _, part := range parts {
				if len(part) != 2 {
					return "", fmt.Errorf("invalid hexadecimal MAC value")
				}
			}
			return strings.Join(parts, ":"), nil
		case "3":
			var raw [8]byte
			copy(raw[:], data)
			return strconv.FormatUint(binary.LittleEndian.Uint64(raw[:]), 10), nil
		}
	}
	return value, nil
}

func Preprocess(kind, value string, params []string) (string, error) {
	if kind == "SNMP_GET_VALUE" {
		if len(params) != 1 || params[0] != "1" && params[0] != "2" && params[0] != "3" {
			return "", fmt.Errorf("SNMP get format must be 1, 2 or 3")
		}
		value = strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(value, "\r", ""), "\n", ""), " ")
		typeName := "Hex-STRING"
		if params[0] == "3" {
			typeName = "BITS"
		}
		return formatValue(value, typeName, params[0])
	}
	rows, err := ParseWalk(value)
	if err != nil {
		return "", err
	}
	if kind == "SNMP_WALK_VALUE" {
		if len(params) != 2 {
			return "", fmt.Errorf("SNMP walk value requires OID and format")
		}
		oid, err := ResolveOID(params[0])
		if err != nil {
			return "", err
		}
		for _, row := range rows {
			if row.OID == oid {
				return formatValue(row.Value, row.Type, params[1])
			}
		}
		return "", fmt.Errorf("SNMP walk OID not found")
	}
	if len(rows) == 0 {
		return "[]", nil
	}
	if len(params) == 0 || len(params)%3 != 0 {
		return "", fmt.Errorf("SNMP walk JSON requires field/OID/format triples")
	}
	objects := map[string]map[string]string{}
	for i := 0; i < len(params); i += 3 {
		prefix, err := ResolveOID(params[i+1])
		if err != nil {
			return "", err
		}
		for _, row := range rows {
			if !strings.HasPrefix(row.OID, prefix+".") {
				continue
			}
			index := strings.TrimPrefix(row.OID, prefix+".")
			v, err := formatValue(row.Value, row.Type, params[i+2])
			if err != nil {
				return "", err
			}
			if objects[index] == nil {
				objects[index] = map[string]string{"{#SNMPINDEX}": index}
			}
			if _, exists := objects[index][params[i]]; !exists {
				objects[index][params[i]] = v
			}
		}
	}
	keys := make([]string, 0, len(objects))
	for key := range objects {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return compareOIDs(keys[i], keys[j]) < 0 })
	output := make([]map[string]string, 0, len(keys))
	for _, key := range keys {
		output = append(output, objects[key])
	}
	b, err := json.Marshal(output)
	return string(b), err
}
