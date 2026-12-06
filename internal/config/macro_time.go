package config

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

var locations = struct {
	sync.RWMutex
	zones map[string]*time.Location
}{zones: make(map[string]*time.Location)}

// LoadLocation returns the configured server zone. An empty zone defaults to UTC.
func LoadLocation(zone string) (*time.Location, error) {
	switch zone {
	case "", "UTC":
		return time.UTC, nil
	case "Local":
		return time.Local, nil
	}
	if zone != strings.TrimSpace(zone) || strings.IndexFunc(zone, unicode.IsControl) >= 0 ||
		strings.Contains(zone, "/.") || strings.HasPrefix(zone, "./") || strings.Contains(zone, "//") ||
		strings.HasPrefix(zone, "/") || strings.HasSuffix(zone, "/") {
		return nil, fmt.Errorf("invalid timezone name")
	}
	locations.RLock()
	loc := locations.zones[zone]
	locations.RUnlock()
	if loc != nil {
		return loc, nil
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, err
	}
	locations.Lock()
	defer locations.Unlock()
	if cached := locations.zones[zone]; cached != nil {
		return cached, nil
	}
	if len(locations.zones) < 1024 {
		locations.zones[zone] = loc
	}
	return loc, nil
}

func formatMacroTime(value string, args []string) (string, error) {
	return formatMacroTimeIn(value, args, "UTC")
}
func formatMacroTimeIn(value string, args []string, zone string) (string, error) {
	loc, err := LoadLocation(zone)
	if err != nil {
		return "", err
	}
	var t time.Time
	if n, e := strconv.ParseInt(value, 10, 64); e == nil {
		t = time.Unix(n, 0).In(loc)
	} else {
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006.01.02", "15:04:05"} {
			t, err = time.ParseInLocation(layout, value, loc)
			if err == nil {
				break
			}
		}
		if err != nil {
			return "", err
		}
	}
	if len(args) > 1 {
		t, err = ShiftTime(t, "now"+args[1])
		if err != nil {
			return "", err
		}
	}
	return strftime(t, args[0])
}

var layouts = map[byte]string{'Y': "2006", 'y': "06", 'm': "01", 'd': "02", 'e': "_2", 'H': "15", 'I': "03", 'M': "04", 'S': "05", 'p': "PM", 'a': "Mon", 'A': "Monday", 'b': "Jan", 'h': "Jan", 'B': "January", 'z': "-0700", 'Z': "MST", 'F': "2006-01-02", 'T': "15:04:05", 'R': "15:04", 'D': "01/02/06", 'x': "01/02/06", 'X': "15:04:05", 'c': "Mon Jan _2 15:04:05 2006"}

func strftime(t time.Time, format string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			out.WriteByte(format[i])
			continue
		}
		i++
		if i == len(format) {
			return "", fmt.Errorf("incomplete time format")
		}
		directive := format[i]
		text := ""
		if layout, ok := layouts[directive]; ok {
			text = t.Format(layout)
		} else {
			switch directive {
			case '%':
				text = "%"
			case 'n':
				text = "\n"
			case 't':
				text = "\t"
			case 's':
				text = strconv.FormatInt(t.Unix(), 10)
			case 'j':
				text = fmt.Sprintf("%03d", t.YearDay())
			case 'w':
				text = strconv.Itoa(int(t.Weekday()))
			case 'u':
				text = strconv.Itoa((int(t.Weekday())+6)%7 + 1)
			case 'V':
				_, week := t.ISOWeek()
				text = fmt.Sprintf("%02d", week)
			case 'G':
				year, _ := t.ISOWeek()
				text = strconv.Itoa(year)
			case 'g':
				year, _ := t.ISOWeek()
				text = fmt.Sprintf("%02d", year%100)
			case 'U':
				text = fmt.Sprintf("%02d", (t.YearDay()+6-int(t.Weekday()))/7)
			case 'W':
				text = fmt.Sprintf("%02d", (t.YearDay()+6-(int(t.Weekday())+6)%7)/7)
			case 'C':
				text = fmt.Sprintf("%02d", t.Year()/100)
			default:
				return "", fmt.Errorf("unsupported time format directive")
			}
		}
		out.WriteString(text)
	}
	return out.String(), nil
}

// ExpandLLD preserves unknown macros for the usual unresolved-object validation.
// JSONPath embeds macro values in quoted strings and requires escaping quotes
// and backslashes after executing the macro function.
func ExpandLLD(s string, macros map[string]string, jsonPath bool, profiles ...string) (string, error) {
	if strings.IndexByte(s, '{') < 0 {
		if len(s) > maxMacroExpansionBytes {
			return "", errMacroLimit
		}
		return s, nil
	}
	var transform func(string) string
	if jsonPath {
		transform = escapeJSONPathMacro
	}
	return expandMacroText(s, func(token string) (string, bool, error) { value, ok := macros[token]; return value, ok, nil }, true, transform, profiles...)
}

func escapeJSONPathMacro(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}
