package snmp

import (
	"fmt"
	"strings"
)

type Spec struct {
	Kind                 string
	OIDs, Fields         []string
	IndexOID, IndexValue string
}

// Parameters follows Zabbix item-key quoting: commas in quoted strings and
// nested brackets do not separate parameters; only quote/backslash are escaped.
func Parameters(text string) (string, []string, error) {
	start := -1
	quoted := false
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && quoted && i+1 < len(text) {
			i++
			continue
		}
		if text[i] == '"' {
			quoted = !quoted
		}
		if text[i] == '[' && !quoted {
			start = i
			break
		}
	}
	if start < 0 {
		return text, nil, nil
	}
	if !strings.HasSuffix(text, "]") {
		return "", nil, fmt.Errorf("missing closing bracket")
	}
	var out []string
	var part strings.Builder
	quoted = false
	stripQuotes := false
	closedQuote := false
	depth := 0
	s := text[start+1 : len(text)-1]
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if closedQuote {
			if ch == ',' && depth == 0 {
				out = append(out, part.String())
				part.Reset()
				stripQuotes, closedQuote = false, false
				continue
			}
			if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
				continue
			}
			return "", nil, fmt.Errorf("unexpected character after closing quote")
		}
		if ch == '\\' && quoted && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\') {
			if !stripQuotes {
				part.WriteByte(ch)
			}
			i++
			part.WriteByte(s[i])
			continue
		}
		if ch == '"' {
			if !quoted {
				stripQuotes = strings.TrimSpace(part.String()) == "" && depth == 0
				if stripQuotes {
					part.Reset()
				}
			} else if stripQuotes {
				closedQuote = true
			}
			quoted = !quoted
			if !stripQuotes {
				part.WriteByte(ch)
			}
			continue
		}
		if !quoted {
			if ch == '[' {
				depth++
			}
			if ch == ']' {
				depth--
				if depth < 0 {
					return "", nil, fmt.Errorf("unbalanced parameter brackets")
				}
			}
			if ch == ',' && depth == 0 {
				out = append(out, strings.TrimSpace(part.String()))
				part.Reset()
				stripQuotes, closedQuote = false, false
				continue
			}
		}
		part.WriteByte(ch)
	}
	if quoted || depth != 0 {
		return "", nil, fmt.Errorf("unbalanced parameter quoting")
	}
	if closedQuote {
		out = append(out, part.String())
	} else {
		out = append(out, strings.TrimSpace(part.String()))
	}
	return text[:start], out, nil
}

func ParseSpec(text string) (Spec, error) {
	name, args, err := Parameters(text)
	s := Spec{}
	if err != nil {
		return s, err
	}
	switch name {
	case "walk", "get":
		if len(args) == 0 || len(args) > 128 || name == "get" && len(args) != 1 {
			return s, fmt.Errorf("invalid SNMP %s OID count", name)
		}
		s.Kind = name
		s.OIDs = args
	case "discovery":
		if len(args) == 0 || len(args)%2 != 0 || len(args) > 256 {
			return s, fmt.Errorf("SNMP discovery requires macro/OID pairs")
		}
		s.Kind = name
		seen := map[string]bool{}
		for i := 0; i < len(args); i += 2 {
			if !strings.HasPrefix(args[i], "{#") || !strings.HasSuffix(args[i], "}") || seen[args[i]] || args[i] == "{#SNMPINDEX}" {
				return s, fmt.Errorf("invalid or repeated SNMP discovery macro")
			}
			seen[args[i]] = true
			s.Fields = append(s.Fields, args[i])
			s.OIDs = append(s.OIDs, args[i+1])
		}
	default:
		s.Kind = "scalar"
		s.OIDs = []string{name}
		if args != nil {
			if len(args) != 3 || args[0] != "index" {
				return s, fmt.Errorf("dynamic OID requires [index,OID,value]")
			}
			s.Kind = "index"
			s.IndexOID = args[1]
			s.IndexValue = args[2]
		}
	}
	for i, oid := range s.OIDs {
		resolved, e := ResolveOID(oid)
		if e != nil {
			return s, e
		}
		s.OIDs[i] = resolved
	}
	if s.Kind == "index" {
		s.IndexOID, err = ResolveOID(s.IndexOID)
	}
	return s, err
}
