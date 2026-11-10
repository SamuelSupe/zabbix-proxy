package snmp

import "time"

// LogTimestamp reads Zabbix's position-based log format. Non-digits and literal
// positions are skipped; seconds are optional. Like mktime, time.Date normalizes
// overflowing date components and uses the receiver's local timezone.
func LogTimestamp(message, format string) int64 {
	parts := map[byte]int{}
	for i := 0; i < len(message) && i < len(format); i++ {
		if message[i] < '0' || message[i] > '9' {
			continue
		}
		switch format[i] {
		case 'y', 'M', 'd', 'h', 'm', 's':
			value := parts[format[i]]*10 + int(message[i]-'0')
			if value > 1<<30 {
				return 0
			}
			parts[format[i]] = value
		}
	}
	for _, part := range []byte{'y', 'M', 'd', 'h', 'm'} {
		// Midnight and minute zero still count as fields.
		if _, ok := parts[part]; !ok {
			return 0
		}
	}
	timestamp := time.Date(parts['y'], time.Month(parts['M']), parts['d'], parts['h'], parts['m'], parts['s'], 0, time.Local).Unix()
	if timestamp <= 0 {
		return 0
	}
	return int64(int32(timestamp))
}
