package engine

import (
	"math"
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"time"
	"zabbix-proxy/internal/config"
)

var timeFunctions = map[string]bool{"date": true, "dayofmonth": true, "dayofweek": true, "now": true, "time": true}
var statisticalFunctions = map[string]bool{"stddevpop": true, "stddevsamp": true, "varpop": true, "varsamp": true, "sumofsquares": true, "mad": true, "skewness": true, "kurtosis": true}

func asUint(v val) (uint64, bool) {
	if v.integer {
		return v.u, true
	}
	if v.str {
		n, e := strconv.ParseUint(v.s, 10, 64)
		return n, e == nil
	}
	if !v.known || v.n < 0 || v.n >= math.Exp2(64) || math.IsInf(v.n, 0) || math.IsNaN(v.n) {
		return 0, false
	}
	return uint64(v.n), true
}
func numeric(v val) (float64, bool) {
	if v.str {
		n, e := strconv.ParseFloat(v.s, 64)
		return n, e == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	return v.n, v.known && !v.vector
}
func textValue(s string) val {
	if len(s) > maxStringFunctionBytes {
		return val{}
	}
	return val{s: s, str: true, known: true}
}
func dateTimeValue(fn string, clock int64, zone string) val {
	if fn == "now" {
		return num(float64(clock))
	}
	loc := time.UTC
	if zone != "" {
		var err error
		loc, err = config.LoadLocation(zone)
		if err != nil {
			return val{}
		}
	}
	t := time.Unix(clock, 0).In(loc)
	switch fn {

	case "date":
		return num(float64(t.Year()*10000 + int(t.Month())*100 + t.Day()))
	case "time":
		return num(float64(t.Hour()*10000 + t.Minute()*100 + t.Second()))
	case "dayofmonth":
		return num(float64(t.Day()))
	case "dayofweek":
		return num(float64((int(t.Weekday())+6)%7 + 1))
	}
	return val{}
}
func extendedValueFunction(name string, v []val) (val, bool) {
	a := v[0]
	if strings.HasPrefix(name, "bit") && name != "bitlength" {
		left, ok := asUint(a)
		if !ok {
			return val{}, true
		}
		if name == "bitnot" {
			return unum(^left), true
		}
		right, ok := asUint(v[1])
		if !ok {
			return val{}, true
		}
		switch name {
		case "bitand":
			return unum(left & right), true
		case "bitor":
			return unum(left | right), true
		case "bitxor":
			return unum(left ^ right), true
		case "bitlshift":
			if right > 63 {
				return val{}, true
			}
			return unum(left << right), true
		case "bitrshift":
			if right > 63 {
				return val{}, true
			}
			return unum(left >> right), true
		}
	}
	switch name {
	case "bytelength", "bitlength":
		if a.integer || (!a.str && a.known && a.n == math.Trunc(a.n)) {
			if n, ok := asUint(a); ok {
				length := bits.Len64(n)
				if name == "bytelength" {
					length = (length + 7) / 8
				}
				return num(float64(length)), true
			}
		}
		length := len(valueString(a))
		if name == "bitlength" {
			length *= 8
		}
		return num(float64(length)), true
	case "ascii":
		s := valueString(a)
		if s == "" {
			return val{}, true
		}
		return unum(uint64(s[0])), true
	case "char":
		n, ok := asUint(a)
		if !ok || n > 255 {
			return val{}, true
		}
		if n == 0 {
			return textValue(""), true
		}
		return textValue(string([]byte{byte(n)})), true
	case "trim", "ltrim", "rtrim":
		cut := " \t\r\n"
		if len(v) > 1 {
			cut = valueString(v[1])
		}
		text := valueString(a)
		switch name {
		case "trim":
			text = strings.Trim(text, cut)
		case "ltrim":
			text = strings.TrimLeft(text, cut)
		case "rtrim":
			text = strings.TrimRight(text, cut)
		}
		return textValue(text), true
	case "replace":
		text, old, replacement := valueString(a), valueString(v[1]), valueString(v[2])
		const maxResult = 1 << 20
		count := strings.Count(text, old)
		growth := len(replacement) - len(old)
		if growth > 0 && (len(text) > maxResult || count > (maxResult-len(text))/growth) ||
			growth <= 0 && len(text)+count*growth > maxResult {
			return val{}, true
		}
		return textValue(strings.ReplaceAll(text, old, replacement)), true
	case "repeat":
		n, ok := asUint(v[1])
		s := valueString(a)
		if !ok || n > 1<<20 || uint64(len(s))*n > 1<<20 {
			return val{}, true
		}
		return textValue(strings.Repeat(s, int(n))), true
	case "mid", "insert":
		text := valueString(a)
		start, ok := asUint(v[1])
		length, good := asUint(v[2])
		if !ok || !good || start < 1 || start > uint64(len(text)) {
			return val{}, true
		}
		begin, _ := runeOffset(text, start-1)
		if begin == len(text) {
			return val{}, true
		}
		tail := text[begin:]
		if name == "mid" {
			scan := tail[:min(len(tail), maxStringFunctionBytes+1)]
			end, _ := runeOffset(scan, length)
			return boundedRuneText(scan[:end], "", ""), true
		}
		replacement := valueString(v[3])
		if begin+len(replacement) > maxStringFunctionBytes {
			return val{}, true
		}
		end, complete := runeOffset(tail, length)
		if !complete {
			return val{}, true
		}
		return boundedRuneText(text[:begin], replacement, tail[end:]), true
	case "between":
		if a.integer && v[1].integer && v[2].integer {
			return boolean(a.u >= v[1].u && a.u <= v[2].u), true
		}
		xOp, loOp, hiOp := a.numericOperand(), v[1].numericOperand(), v[2].numericOperand()
		if xOp.integer && loOp.integer && hiOp.integer {
			return boolean(xOp.u >= loOp.u && xOp.u <= hiOp.u), true
		}
		low, ok := numeric(v[1])
		high, good := numeric(v[2])
		x, valid := numeric(a)
		if !ok || !good || !valid {
			return val{}, true
		}
		return boolean(x >= low-zabbixFloatEpsilon && x <= high+zabbixFloatEpsilon), true
	case "in":
		for _, other := range v[1:] {
			if a.integer && other.integer {
				if a.u == other.u {
					return num(1), true
				}
			} else if n, ok := numeric(a); ok {
				b, good := numeric(other)
				if good && math.Abs(n-b) <= 1e-6 {
					return num(1), true
				}
			} else if valueString(a) == valueString(other) {
				return num(1), true
			}
		}
		return num(0), true
	}
	if !statisticalFunctions[name] && !strings.Contains(" acos asin atan atan2 cbrt cos cosh cot degrees radians expm1 signum sin sinh tan truncate ", " "+name+" ") {
		return val{}, false
	}
	numbers := make([]float64, len(v))
	for i, value := range v {
		n, ok := numeric(value)
		if !ok {
			return val{}, true
		}
		numbers[i] = n
	}
	x := numbers[0]
	result := x
	switch name {
	case "acos":
		result = math.Acos(x)
	case "asin":
		result = math.Asin(x)
	case "atan":
		result = math.Atan(x)
	case "atan2":
		result = math.Atan2(x, numbers[1])
	case "cbrt":
		result = math.Cbrt(x)
	case "cos":
		result = math.Cos(x)
	case "cosh":
		result = math.Cosh(x)
	case "cot":
		result = 1 / math.Tan(x)
	case "degrees":
		result = x * 180 / math.Pi
	case "radians":
		result = x * math.Pi / 180
	case "expm1":
		result = math.Expm1(x)
	case "signum":
		if x > 0 {
			result = 1
		} else if x < 0 {
			result = -1
		} else {
			result = 0
		}
	case "sin":
		result = math.Sin(x)
	case "sinh":
		result = math.Sinh(x)
	case "tan":
		result = math.Tan(x)
	case "truncate":
		p := numbers[1]
		if p != math.Trunc(p) || p < 0 || p > 15 {
			return val{}, true
		}
		if math.Abs(x) >= 1<<53 {
			result = x
		} else {
			scale := math.Pow10(int(p))
			result = math.Trunc(x*scale) / scale
		}
	default:
		if !statisticalFunctions[name] {
			return val{}, false
		}
		return statistics(name, numbers), true
	}
	return num(result), true
}
func statistics(name string, values []float64) val {
	if len(values) == 0 {
		return val{}
	}
	for _, v := range values {
		if !finiteFloat(v) {
			return val{}
		}
	}
	if name == "sumofsquares" {
		sum := 0.0
		for _, v := range values {
			sum += v * v
		}
		return num(sum)
	}
	if name == "mad" {
		sorted := append([]float64(nil), values...)
		sort.Float64s(sorted)
		median := func(v []float64) float64 {
			m := len(v) / 2
			if len(v)%2 == 1 {
				return v[m]
			}
			return (v[m-1] + v[m]) / 2
		}
		m := median(sorted)
		for i, v := range sorted {
			sorted[i] = math.Abs(v - m)
		}
		sort.Float64s(sorted)
		return num(median(sorted))
	}
	mean := 0.0
	for _, v := range values {
		mean += v / float64(len(values))
	}
	maxAbsDev := 0.0
	for _, v := range values {
		if d := math.Abs(v - mean); d > maxAbsDev {
			maxAbsDev = d
		}
	}
	n := float64(len(values))
	if maxAbsDev == 0 {
		switch name {
		case "varpop", "stddevpop":
			return num(0)
		case "varsamp", "stddevsamp":
			if len(values) < 2 {
				return val{}
			}
			return num(0)
		default:
			return val{}
		}
	}
	second, third, fourth := 0.0, 0.0, 0.0
	for _, v := range values {
		d := (v - mean) / maxAbsDev
		d2 := d * d
		second += d2
		third += d2 * d
		fourth += d2 * d2
	}
	normVar := second / n
	switch name {
	case "varpop":
		return num(normVar * maxAbsDev * maxAbsDev)
	case "varsamp":
		if len(values) < 2 {
			return val{}
		}
		return num((second / (n - 1)) * maxAbsDev * maxAbsDev)
	case "stddevpop":
		return num(math.Sqrt(normVar) * maxAbsDev)
	case "stddevsamp":
		if len(values) < 2 {
			return val{}
		}
		return num(math.Sqrt(second/(n-1)) * maxAbsDev)
	case "skewness":
		if normVar == 0 {
			return val{}
		}
		return num((third / n) / math.Pow(normVar, 1.5))
	case "kurtosis":
		if normVar == 0 {
			return val{}
		}
		return num((fourth / n) / (normVar * normVar))
	}
	return val{}
}
