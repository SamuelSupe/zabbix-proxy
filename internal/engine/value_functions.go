package engine

import (
	"errors"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"unicode/utf8"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/store"
)

var valueFunctions = map[string][2]int{
	"jsonpath": {2, 3}, "xmlxpath": {2, 3}, "rand": {0, 0},
	"histogram_quantile": {2, 4096}, "count": {1, 3}, "bitand": {2, 2}, "bitor": {2, 2}, "bitxor": {2, 2}, "bitnot": {1, 1}, "bitlshift": {2, 2}, "bitrshift": {2, 2},
	"acos": {1, 1}, "asin": {1, 1}, "atan": {1, 1}, "atan2": {2, 2}, "cbrt": {1, 1}, "cos": {1, 1}, "cosh": {1, 1}, "cot": {1, 1}, "degrees": {1, 1}, "e": {0, 0}, "expm1": {1, 1}, "pi": {0, 0}, "radians": {1, 1}, "signum": {1, 1}, "sin": {1, 1}, "sinh": {1, 1}, "tan": {1, 1}, "truncate": {2, 2},
	"stddevpop": {1, 2}, "stddevsamp": {1, 2}, "varpop": {1, 2}, "varsamp": {1, 2}, "sumofsquares": {1, 2}, "mad": {1, 2}, "skewness": {1, 2}, "kurtosis": {1, 2},
	"ascii": {1, 1}, "bitlength": {1, 1}, "char": {1, 1}, "insert": {4, 4}, "mid": {3, 3}, "repeat": {2, 2}, "replace": {3, 3}, "trim": {1, 2}, "ltrim": {1, 2}, "rtrim": {1, 2}, "between": {3, 3}, "in": {2, 4096},
	"date": {0, 0}, "dayofmonth": {0, 0}, "dayofweek": {0, 0}, "now": {0, 0}, "time": {0, 0},

	"length": {1, 1}, "bytelength": {1, 1}, "concat": {2, 4096}, "left": {2, 2}, "right": {2, 2},
	"abs": {1, 1}, "ceil": {1, 1}, "floor": {1, 1}, "sqrt": {1, 1}, "exp": {1, 1}, "log": {1, 1},
	"log10": {1, 1}, "power": {2, 2}, "mod": {2, 2}, "round": {2, 2}, "min": {1, 4096}, "max": {1, 4096}, "sum": {1, 4096}, "avg": {1, 4096},
}

func valueString(v val) string {
	if v.str {
		return v.s
	}
	if v.integer {
		return strconv.FormatUint(v.u, 10)
	}
	return strconv.FormatFloat(v.n, 'g', -1, 64)
}

func evaluateValueFunction(name string, values []val) val {
	return evaluateValueFunctionWithRegex(name, values, nil)
}

func evaluateValueFunctionWithRegex(name string, values []val, groups map[string][]config.RegularExpression) val {
	if name == "histogram_quantile" {
		return histogramQuantile(values)
	}
	if name == "count" {
		if len(values) == 0 || !values[0].known || !values[0].vector {
			return val{}
		}
		if len(values) == 1 {
			return unum(uint64(len(values[0].vec)))
		}
		for _, v := range values[1:] {
			if !v.known || v.vector {
				return val{}
			}
		}
		samples := make([]store.Sample, len(values[0].vec))
		for i, v := range values[0].vec {
			if !v.known || v.vector {
				return val{}
			}
			kind := "float"
			if v.integer {
				kind = "uint"
			} else if v.str {
				kind = "text"
			}
			samples[i] = store.Sample{Value: valueString(v), Type: kind}
		}
		args := []string{"", ""}
		for _, v := range values[1:] {
			args = append(args, strconv.Quote(valueString(v)))
		}
		n, err := countMatching(samples, args, groups)
		if err != nil {
			return val{}
		}
		return unum(uint64(n))
	}
	if len(values) == 1 && values[0].vector {
		values = values[0].vec
	}
	if len(values) == 0 {
		if name == "e" {
			return num(math.E)
		}
		if name == "pi" {
			return num(math.Pi)
		}
		if name == "rand" {
			return unum(uint64(rand.IntN(1 << 31)))
		}
		return val{}
	}
	for _, v := range values {
		if v.vector {
			return val{}
		}
	}
	if name == "jsonpath" || name == "xmlxpath" {
		if !values[0].str || !values[1].str {
			return val{}
		}
		var result string
		var missing bool
		var err error
		if name == "jsonpath" {
			result, err = jsonPath(values[0].s, values[1].s)
			missing = errors.Is(err, errJSONPathNoMatch)
		} else {
			result, missing, err = native.XPathResult(values[0].s, values[1].s)
		}
		if missing && len(values) == 3 {
			return values[2]
		}
		if err != nil || missing {
			return val{}
		}
		return textValue(result)
	}
	if result, handled := extendedValueFunction(name, values); handled {
		return result
	}

	switch name {
	case "length":
		return num(float64(utf8.RuneCountInString(valueString(values[0]))))
	case "concat":
		var out strings.Builder
		for _, value := range values {
			text := valueString(value)
			if out.Len()+len(text) > 1<<20 {
				return val{}
			}
			out.WriteString(text)
		}
		return val{s: out.String(), str: true, known: true}
	case "left", "right":
		count := values[1]
		if count.str {
			n, err := strconv.ParseFloat(count.s, 64)
			if err != nil {
				return val{}
			}
			count = num(n)
		}
		if count.n < 0 || count.n != math.Trunc(count.n) || count.n > 1<<20 {
			return val{}
		}
		text := valueString(values[0])
		n := int(count.n)
		if name == "left" {
			return boundedRuneText(runePrefix(text, n), "", "")
		}
		start := len(text)
		for range n {
			if start == 0 || len(text)-start > maxStringFunctionBytes {
				break
			}
			_, size := utf8.DecodeLastRuneInString(text[:start])
			start -= size
		}
		return boundedRuneText(text[start:], "", "")
	}
	numbers := make([]float64, len(values))
	for i, value := range values {
		n := value.n
		if value.str {
			var err error
			n, err = strconv.ParseFloat(value.s, 64)
			if err != nil {
				return val{}
			}
		}
		numbers[i] = n
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return val{}
		}
	}
	a := numbers[0]
	result := a
	switch name {
	case "abs":
		result = math.Abs(a)
	case "ceil":
		result = math.Ceil(a)
	case "floor":
		result = math.Floor(a)
	case "sqrt":
		result = math.Sqrt(a)
	case "exp":
		result = math.Exp(a)
	case "log":
		result = math.Log(a)
	case "log10":
		result = math.Log10(a)
	case "power":
		result = math.Pow(a, numbers[1])
	case "mod":
		result = math.Mod(a, numbers[1])
	case "round":
		precision := 0.0
		if len(numbers) > 1 {
			precision = numbers[1]
		}
		if precision != math.Trunc(precision) || precision < -15 || precision > 15 {
			return val{}
		}
		if precision >= 0 && math.Abs(a) >= 1<<53 {
			result = a
		} else {
			factor := math.Pow10(int(precision))
			result = math.Round(a*factor) / factor
		}
	case "min", "max":
		for _, n := range numbers[1:] {
			if name == "min" {
				result = math.Min(result, n)
			} else {
				result = math.Max(result, n)
			}
		}
	case "sum", "avg":
		result = 0
		for _, n := range numbers {
			result += n
		}
		if name == "avg" {
			result /= float64(len(numbers))
		}
	default:
		return val{}
	}
	if math.IsNaN(result) || math.IsInf(result, 0) {
		return val{}
	}
	return num(result)
}
