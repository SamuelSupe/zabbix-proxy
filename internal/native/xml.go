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
	encoded, err := json.Marshal(map[string]any{root.Name: convert(root)})
	return string(encoded), err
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
	nodes := 0
	var write func(string, any, int) error
	write = func(name string, value any, depth int) error {
		nodes++
		if depth > 128 || nodes > 100000 {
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
					if !validXMLName(name) {
						return fmt.Errorf("invalid XML attribute name")
					}
					value := ""
					if object[key] != nil {
						value = fmt.Sprint(object[key])
					}
					start.Attr = append(start.Attr, xml.Attr{Name: xml.Name{Local: name}, Value: value})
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
					if err := encoder.EncodeToken(xml.CharData(fmt.Sprint(object[key]))); err != nil {
						return err
					}
				} else if err := write(key, object[key], depth+1); err != nil {
					return err
				}
			}
		} else if value != nil {
			if err := encoder.EncodeToken(xml.CharData(fmt.Sprint(value))); err != nil {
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
