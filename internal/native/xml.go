package native

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

type xmlValue struct {
	Name       string
	Attributes map[string]string
	Text       strings.Builder
	Children   []*xmlValue
}

func xmlName(n xml.Name) string {
	if n.Space != "" {
		return n.Space + ":" + n.Local
	}
	return n.Local
}
func XMLToJSON(value string) (string, error) {
	if len(value) > 32<<20 {
		return "", fmt.Errorf("XML exceeds 32 MiB")
	}
	if !utf8.ValidString(value) {
		return "", fmt.Errorf("XML must be valid UTF-8")
	}
	decoder := xml.NewDecoder(strings.NewReader(value))
	var root *xmlValue
	var stack []*xmlValue
	nodes := 0
	for tokens := 0; ; tokens++ {
		token, err := decoder.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if tokens >= 500000 {
			return "", fmt.Errorf("XML complexity limit exceeded")
		}
		switch token := token.(type) {
		case xml.StartElement:
			nodes++
			tokens += len(token.Attr)
			if nodes > 100000 || len(stack) >= 128 || tokens >= 500000 {
				return "", fmt.Errorf("XML complexity limit exceeded")
			}
			node := &xmlValue{Name: xmlName(token.Name), Attributes: map[string]string{}}
			for _, a := range token.Attr {
				node.Attributes[xmlName(a.Name)] = a.Value
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			} else {
				if root != nil {
					return "", fmt.Errorf("multiple XML roots")
				}
				root = node
			}
			stack = append(stack, node)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].Name != xmlName(token.Name) {
				return "", fmt.Errorf("unbalanced XML")
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Text.Write(token)
			}
		case xml.ProcInst:
			if strings.EqualFold(token.Target, "xml") {
				if enc := xmlDeclaredEncoding(string(token.Inst)); enc != "" &&
					!strings.EqualFold(enc, "utf-8") && !strings.EqualFold(enc, "utf8") &&
					!strings.EqualFold(enc, "us-ascii") && !strings.EqualFold(enc, "ascii") {
					return "", fmt.Errorf("unsupported XML encoding %q", enc)
				}
			}
		case xml.Directive:
			return "", fmt.Errorf("XML directives are not supported")
		}
	}
	if root == nil || len(stack) > 0 {
		return "", fmt.Errorf("invalid XML document")
	}
	// RawToken preserves prefixes. Let libxml2 validate document semantics only
	// after the streaming limits above have bounded the DOM.
	if _, _, err := xpathDocument(value, "boolean(/*)", false); err != nil {
		return "", err
	}
	var convert func(*xmlValue) any
	convert = func(node *xmlValue) any {
		text := node.Text.String()
		if len(node.Attributes) == 0 && len(node.Children) == 0 {
			if text == "" {
				return nil
			}
			return text
		}
		result := map[string]any{}
		for key, value := range node.Attributes {
			result["@"+key] = value
		}
		for _, child := range node.Children {
			value := convert(child)
			previous, ok := result[child.Name]
			if !ok {
				result[child.Name] = value
			} else if array, ok := previous.([]any); ok {
				result[child.Name] = append(array, value)
			} else {
				result[child.Name] = []any{previous, value}
			}
		}
		if len(node.Children) == 0 && text != "" {
			result["#text"] = text
		}
		return result
	}
	payload := map[string]any{root.Name: convert(root)}
	if xmlJSONSize(payload, 32<<20) > 32<<20 {
		return "", fmt.Errorf("JSON output exceeds 32 MiB")
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	if len(encoded) > 32<<20 {
		return "", fmt.Errorf("JSON output exceeds 32 MiB")
	}
	return string(encoded), nil
}

var xmlJSONInvalidUTF8Size = func() int {
	raw, _ := json.Marshal("\xff")
	return len(raw) - 2
}()

func xmlJSONStringSize(s string, limit int) int {
	n := 2
	if len(s) > limit-n {
		return limit + 1
	}
	for i := 0; i < len(s) && n <= limit; {
		b := s[i]
		if b < utf8.RuneSelf {
			switch {
			case b == '"' || b == '\\' || b == '\b' || b == '\f' || b == '\n' || b == '\r' || b == '\t':
				n += 2
			case b < 0x20 || b == '<' || b == '>' || b == '&':
				n += 6
			default:
				n++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == '\u2028' || r == '\u2029' {
			n += 6
		} else if r == utf8.RuneError && size == 1 {
			n += xmlJSONInvalidUTF8Size
		} else {
			n += size
		}
		i += size
	}
	return n
}

func xmlJSONSize(v any, limit int) int {
	if limit < 0 {
		return 1
	}
	switch x := v.(type) {
	case nil:
		return 4
	case string:
		return xmlJSONStringSize(x, limit)
	case []any:
		n := 2
		for i, item := range x {
			if i != 0 {
				n++
			}
			n += xmlJSONSize(item, limit-n)
			if n > limit {
				return n
			}
		}
		return n
	case map[string]any:
		n := 2
		first := true
		for k, item := range x {
			if !first {
				n++
			}
			first = false
			n += xmlJSONStringSize(k, limit-n) + 1
			if n > limit {
				return n
			}
			n += xmlJSONSize(item, limit-n)
			if n > limit {
				return n
			}
		}
		return n
	default:
		return limit + 1
	}
}

func xmlScalarValue(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case json.Number:
		return x.String(), nil
	case bool:
		if x {
			return "true", nil
		}
		return "false", nil
	default:
		return "", fmt.Errorf("XML attribute or text value must be scalar")
	}
}

func validXMLName(name string) bool {
	for i, r := range name {
		if r == ':' || r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' ||
			r >= 0xc0 && r <= 0xd6 || r >= 0xd8 && r <= 0xf6 || r >= 0xf8 && r <= 0x2ff ||
			r >= 0x370 && r <= 0x37d || r >= 0x37f && r <= 0x1fff || r >= 0x200c && r <= 0x200d ||
			r >= 0x2070 && r <= 0x218f || r >= 0x2c00 && r <= 0x2fef || r >= 0x3001 && r <= 0xd7ff ||
			r >= 0xf900 && r <= 0xfdcf || r >= 0xfdf0 && r <= 0xfffd || r >= 0x10000 && r <= 0xeffff {
			continue
		}
		if i == 0 || !(r == '-' || r == '.' || r >= '0' && r <= '9' || r == 0xb7 || r >= 0x300 && r <= 0x36f || r >= 0x203f && r <= 0x2040) {
			return false
		}
	}
	return name != ""
}

func JSONToXML(value string) (string, error) {
	if len(value) > 32<<20 {
		return "", fmt.Errorf("JSON exceeds 32 MiB")
	}
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return "", err
	}
	if decoder.Decode(new(any)) != io.EOF || len(document) != 1 {
		return "", fmt.Errorf("XML conversion requires one root")
	}
	out := limitedXMLBuffer{limit: 32 << 20}
	encoder := xml.NewEncoder(&out)
	nodes, tokens := 0, 0
	var write func(string, any, int) error
	write = func(name string, value any, depth int) error {
		nodes++
		tokens++
		if depth > 128 || nodes > 100000 || tokens > 500000 {
			return fmt.Errorf("XML complexity limit exceeded")
		}
		if !validXMLName(name) {
			return fmt.Errorf("invalid XML name")
		}
		if array, ok := value.([]any); ok {
			for _, item := range array {
				if err := write(name, item, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		start := xml.StartElement{Name: xml.Name{Local: name}}
		object, structured := value.(map[string]any)
		keys := []string{}
		if structured {
			for key := range object {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if name, ok := strings.CutPrefix(key, "@"); ok {
					tokens++
					if tokens > 500000 {
						return fmt.Errorf("XML complexity limit exceeded")
					}
					if !validXMLName(name) {
						return fmt.Errorf("invalid XML attribute name")
					}
					attrVal, err := xmlScalarValue(object[key])
					if err != nil {
						return err
					}
					start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: name}, Value: attrVal})
				}
			}
		}
		if err := encoder.EncodeToken(start); err != nil {
			return err
		}
		if structured {
			for _, key := range keys {
				if strings.HasPrefix(key, "@") {
					continue
				}
				if key == "#text" {
					if object[key] == nil {
						continue
					}
					textVal, err := xmlScalarValue(object[key])
					if err != nil {
						return err
					}
					if err := encoder.EncodeToken(xml.CharData(textVal)); err != nil {
						return err
					}
				} else if err := write(key, object[key], depth+1); err != nil {
					return err
				}
			}
		} else if value != nil {
			textVal, err := xmlScalarValue(value)
			if err != nil {
				return err
			}
			if err := encoder.EncodeToken(xml.CharData(textVal)); err != nil {
				return err
			}
		}
		return encoder.EncodeToken(start.End())
	}
	for name, value := range document {
		if err := write(name, value, 0); err != nil {
			return "", err
		}
	}
	if err := encoder.Flush(); err != nil {
		return "", err
	}
	if _, _, err := xpathDocument(out.buf.String(), "boolean(/*)", false); err != nil {
		return "", err
	}
	return out.buf.String(), nil
}

type limitedXMLBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (l *limitedXMLBuffer) Write(p []byte) (int, error) {
	if len(p) > l.limit-l.buf.Len() {
		return 0, fmt.Errorf("XML exceeds 32 MiB")
	}
	return l.buf.Write(p)
}

func xmlDeclaredEncoding(inst string) string {
	s := inst
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
			i++
		}
		start := i
		for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') || s[i] == '_' || s[i] == '-') {
			i++
		}
		name := s[start:i]
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
			i++
		}
		if i >= len(s) || s[i] != '=' {
			if i == start {
				i++
			}
			continue
		}
		i++
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n') {
			i++
		}
		if i >= len(s) || (s[i] != '"' && s[i] != '\'') {
			continue
		}
		quote := s[i]
		i++
		valStart := i
		for i < len(s) && s[i] != quote {
			i++
		}
		val := s[valStart:i]
		if i < len(s) {
			i++
		}
		if strings.EqualFold(name, "encoding") {
			return strings.TrimSpace(val)
		}
	}
	return ""
}
