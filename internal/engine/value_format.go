package engine

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
)

// Display formatting changes inventory and event text, never stored samples.
func formatItemValue(item config.Item, raw, zone string) (string, error) {
	if item.ValueType == "text" || item.ValueType == "log" {
		return raw, nil
	}
	if item.ValueType == "float" {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return "", err
		}
		raw = strconv.FormatFloat(n, 'G', 15, 64)
		if parsed, _ := strconv.ParseFloat(raw, 64); parsed != n || math.Trunc(n) == n {
			raw = strconv.FormatFloat(n, 'g', 17, 64)
		}
	}
	n, numeric := config.MappingNumber(raw)
	if item.ValueMap != nil {
		var fallback *config.ValueMapping
		for _, m := range item.ValueMap.Mappings {
			match := false
			if m.Type == "DEFAULT" {
				copy := m
				fallback = &copy
				continue
			}
			if item.ValueType == "string" {
				if m.Type == "EQUAL" {
					match = m.Value == raw
				}
				if m.Type == "REGEXP" {
					groups, err := native.Regex(m.Value, raw)
					match = err == nil && len(groups) > 0
				}
			} else if numeric == nil {
				bound, err := config.MappingNumber(m.Value)
				switch m.Type {
				case "EQUAL":
					match = err == nil && math.Abs(n-bound) <= 2.22e-16
				case "GREATER_OR_EQUAL":
					match = err == nil && n >= bound
				case "LESS_OR_EQUAL":
					match = err == nil && n <= bound
				case "IN_RANGE":
					ranges, err := config.MappingRanges(m.Value)
					if err != nil {
						return "", err
					}
					for _, interval := range ranges {
						if n >= interval[0] && n <= interval[1] || interval[0] == interval[1] && math.Abs(n-interval[0]) <= 2.22e-16 {
							match = true
							break
						}
					}
				}
			}
			if match {
				return m.NewValue + " (" + raw + ")", nil
			}
		}
		if fallback != nil {
			return fallback.NewValue + " (" + raw + ")", nil
		}
	}
	if item.ValueType == "string" || item.Units == "" || numeric != nil {
		return raw, nil
	}
	unit := item.Units
	if unit == "unixtime" && item.ValueType == "uint" {
		u, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return "", err
		}
		loc, _ := config.LoadLocation(zone)
		if loc == nil {
			loc = time.UTC
		}
		return time.Unix(int64(u), 0).In(loc).Format("2006.01.02 15:04:05"), nil
	}
	if unit == "s" {
		return formatSeconds(n), nil
	}
	if unit == "uptime" {
		v := math.Round(n)
		prefix := ""
		if v < 0 {
			prefix = "-"
			v = -v
		}
		days := math.Floor(v / 86400)
		rem := math.Mod(v, 86400)
		if rem < 0 {
			rem = 0
		}
		if days > 0 {
			label := " days, "
			if days == 1 {
				label = " day, "
			}
			prefix += strconv.FormatFloat(days, 'f', 0, 64) + label
		}
		sec := int(rem)
		return prefix + fmt.Sprintf("%02d:%02d:%02d", sec/3600, (sec/60)%60, sec%60), nil
	}
	prefix := ""
	if strings.HasPrefix(unit, "!") {
		unit = unit[1:]
	} else if unit != "%" && unit != "ms" && unit != "rpm" && unit != "RPM" {
		base := float64(1000)
		if unit == "B" || unit == "Bps" {
			base = 1024
		}
		for _, p := range []string{"K", "M", "G", "T"} {
			if math.Abs(n) < base {
				break
			}
			n /= base
			prefix = p
		}
	}
	text := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(n, 'f', 2, 64), "0"), ".")
	return text + " " + prefix + unit, nil
}

func formatSeconds(n float64) string {
	if math.Abs(n) < 1e15 {
		if math.Floor(math.Abs(n)*1000) == 0 {
			if n == 0 {
				return "0s"
			}
			return "< 1ms"
		}
		n = math.Round(n*1000) / 1000
	} else {
		n = math.Round(n)
	}
	prefix := ""
	if n < 0 {
		prefix = "-"
		n = -n
	}
	var parts []string
	largest := 0
	for _, u := range []struct {
		size float64
		name string
		rank int
	}{{31536000, "y", 5}, {2592000, "M", 4}, {86400, "d", 3}, {3600, "h", 2}, {60, "m", 1}, {1, "s", 0}, {.001, "ms", -1}} {
		if largest >= u.rank+3 {
			break
		}
		value := math.Floor(n/u.size + 1e-9)
		if value == 0 {
			continue
		}
		if len(parts) == 0 {
			largest = u.rank
		}
		parts = append(parts, strconv.FormatFloat(value, 'f', 0, 64)+u.name)
		n -= value * u.size
	}
	return prefix + strings.Join(parts, " ")
}
