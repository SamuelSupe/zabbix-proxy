package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"zabbix-proxy/internal/snmp"
)

// Owned by one master's synchronous dependent traversal. Query results must
// never modify the decoded document, walk, or cached series labels.
type parsedPayload struct {
	raw                  string
	jsonReady, walkReady bool
	doc                  *jsonDoc
	jsonErr, walkErr     error
	walk                 []snmp.WalkValue
	byOID                map[string]int
	lines                []prometheusLine
	promIndexed          bool
	promMetaAfterMetric  bool
	linesByName          map[string][]int
	promComments         []int
	promMeta             map[string][2]string
	series               map[int]cachedSeries
}

func (p *parsedPayload) jsonPath(path string) (string, error) {
	if !strings.HasPrefix(path, "$") {
		return "", fmt.Errorf("JSONPath must start with $")
	}
	if !p.jsonReady {
		p.doc, p.jsonErr = parseJSONDoc(p.raw)
		p.jsonReady = true
	}
	if p.jsonErr != nil {
		return "", p.jsonErr
	}
	return selectedJSONDocText(p.doc, path)
}

func (p *parsedPayload) walkValue(kind string, params []string) (string, error) {
	if !p.walkReady {
		p.walk, p.walkErr = snmp.ParseWalk(p.raw)
		p.walkReady = true
	}
	if p.walkErr != nil {
		return "", p.walkErr
	}
	if kind == "SNMP_WALK_VALUE" {
		if len(params) != 2 {
			return "", fmt.Errorf("SNMP walk value requires OID and format")
		}
		oid, err := snmp.ResolveOID(params[0])
		if err != nil {
			return "", err
		}
		if p.byOID == nil {
			p.byOID = make(map[string]int, len(p.walk))
			for i, row := range p.walk {
				if _, exists := p.byOID[row.OID]; !exists {
					p.byOID[row.OID] = i
				}
			}
		}
		i, ok := p.byOID[oid]
		if !ok {
			return "", fmt.Errorf("SNMP walk OID not found")
		}
		return formatWalkValue(p.walk[i], params[1])
	}
	if len(p.walk) == 0 {
		return "[]", nil
	}
	if len(params) == 0 || len(params)%3 != 0 {
		return "", fmt.Errorf("SNMP walk JSON requires field/OID/format triples")
	}
	objects := map[string]map[string]string{}
	var indexes []string
	for i := 0; i < len(params); i += 3 {
		prefix, err := snmp.ResolveOID(params[i+1])
		if err != nil {
			return "", err
		}
		for _, row := range p.walk {
			index, ok := strings.CutPrefix(row.OID, prefix+".")
			if !ok {
				continue
			}
			value, err := formatWalkValue(row, params[i+2])
			if err != nil {
				return "", err
			}
			if objects[index] == nil {
				indexes = append(indexes, index)
				objects[index] = map[string]string{"{#SNMPINDEX}": index}
			}
			if _, ok := objects[index][params[i]]; !ok {
				objects[index][params[i]] = value
			}
		}
	}
	slices.SortFunc(indexes, compareWalkIndex)
	rows := make([]map[string]string, 0, len(indexes))
	for _, index := range indexes {
		rows = append(rows, objects[index])
	}
	body, err := json.Marshal(rows)
	return string(body), err
}

func formatWalkValue(row snmp.WalkValue, format string) (string, error) {
	if row.Type == "Hex-STRING" && (format == "1" || format == "2" || format == "3") || row.Type == "BITS" && format == "3" {
		// GET conversion normalizes whitespace. Preserve the walk conversion's
		// original treatment of quoted hex strings with trailing whitespace.
		if strings.HasSuffix(row.Value, " ") || strings.ContainsAny(row.Value, "\r\n") {
			quoted := strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(row.Value)
			return snmp.Preprocess("SNMP_WALK_VALUE", row.OID+" = "+row.Type+": \""+quoted+"\"", []string{row.OID, format})
		}
		return snmp.Preprocess("SNMP_GET_VALUE", row.Value, []string{format})
	}
	return row.Value, nil
}
func compareWalkIndex(a, b string) int {
	for a != "" && b != "" {
		x, restA, _ := strings.Cut(a, ".")
		y, restB, _ := strings.Cut(b, ".")
		n, _ := strconv.ParseUint(x, 10, 64)
		m, _ := strconv.ParseUint(y, 10, 64)
		if order := cmp.Compare(n, m); order != 0 {
			return order
		}
		a, b = restA, restB
	}
	return cmp.Compare(len(a), len(b))
}
