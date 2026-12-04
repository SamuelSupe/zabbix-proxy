package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/native"
	"zabbix-proxy/internal/snmp"
)

const maxPreprocessBytes = 32 << 20

var supportedSteps = map[string]bool{}

func init() {
	for _, s := range config.PreprocessingKinds() {
		supportedSteps[s] = true
	}
}

func preprocess(ctx context.Context, it config.Item, value string, clock float64, get func(string) (string, error), updates map[string]string) (string, bool, error) {
	return preprocessSample(ctx, it, value, clock, get, updates, true, nil)
}
func preprocessSample(ctx context.Context, it config.Item, value string, clock float64, get func(string) (string, error), updates map[string]string, convert bool, trace func(string, string, bool, error), runtimes ...*native.JavaScriptRuntime) (string, bool, error) {
	seconds := int64(math.Floor(clock))
	ns := int64(math.Round((clock - float64(seconds)) * 1e9))
	if ns == 1e9 {
		seconds++
		ns = 0
	}
	var js *native.JavaScriptRuntime
	if len(runtimes) > 0 {
		js = runtimes[0]
	}
	return preprocessPipelineWithJS(ctx, it, value, seconds, ns, get, updates, convert, trace, js, nil)
}

func preprocessAt(ctx context.Context, it config.Item, value string, seconds, ns int64, get func(string) (string, error), updates map[string]string) (string, bool, error) {
	return preprocessPipelineAt(ctx, it, value, seconds, ns, get, updates, true, nil)
}
func preprocessPipelineAt(ctx context.Context, it config.Item, value string, seconds, ns int64, get func(string) (string, error), updates map[string]string, convert bool, trace func(string, string, bool, error)) (out string, dropped bool, pipelineErr error) {
	return preprocessPipelineWithJS(ctx, it, value, seconds, ns, get, updates, convert, trace, nil, nil)
}
func preprocessPipelineWithJS(ctx context.Context, it config.Item, value string, seconds, ns int64, get func(string) (string, error), updates map[string]string, convert bool, trace func(string, string, bool, error), js *native.JavaScriptRuntime, cache *parsedPayload) (out string, dropped bool, pipelineErr error) {
	clock := float64(seconds) + float64(ns)/1e9
	prefix := preprocessingPrefix(it)
	pending := map[string]string{}
	resetPreprocessing(it, pending)
	stepFailed := false
	// Replace the complete cache for this invocation at the calculation commit.
	// Unreached steps lose their cache; unhandled errors invalidate every step.
	defer func() {
		for key, state := range pending {
			if pipelineErr != nil && (stepFailed || it.SemanticsVersion == "6.0") {
				state = ""
			}
			updates[key] = state
		}
	}()
	for idx, s := range it.Preprocessing {
		key := fmt.Sprint(prefix, idx)
		p := func(i int) string {
			if i >= len(s.Params) {
				return ""
			}
			return s.Params[i]
		}
		var err error
		discard := false
		if cache != nil && cache.raw != value {
			cache = nil
		}
		switch s.Type {
		case "PROMETHEUS_PATTERN", "PROMETHEUS_TO_JSON":
			value, err = prometheusPreprocess(value, p(0), p(1), p(2), s.Type == "PROMETHEUS_TO_JSON", cache)
		case "XML_TO_JSON":
			value, err = native.XMLToJSON(value)
		case "SNMP_WALK_VALUE", "SNMP_WALK_TO_JSON", "SNMP_GET_VALUE":
			if cache != nil && s.Type != "SNMP_GET_VALUE" {
				value, err = cache.walkValue(s.Type, s.Params)
			} else {
				value, err = snmp.Preprocess(s.Type, value, s.Params)
			}
		case "MULTIPLIER":
			input := strings.Trim(value, " \t\r\n")
			integer, integerError := strconv.ParseUint(input, 10, 64)
			if it.ValueType == "uint" || it.ValueType != "float" && integerError == nil {
				if it.ValueType == "uint" {
					integer, err = unsignedValue(input)
				}
				if err == nil {
					if multiplier, e := strconv.ParseUint(p(0), 10, 64); e == nil {
						high, product := bits.Mul64(integer, multiplier)
						if high != 0 {
							err = fmt.Errorf("unsigned multiplier overflow")
						} else {
							value = strconv.FormatUint(product, 10)
						}
					} else {
						var multiplier float64
						multiplier, err = strconv.ParseFloat(p(0), 64)
						if err == nil && (math.IsNaN(multiplier) || math.IsInf(multiplier, 0) || multiplier < 0) {
							err = fmt.Errorf("unsigned multiplier must be finite and nonnegative")
						}
						if err == nil {
							product := new(big.Float).SetPrec(128).Mul(new(big.Float).SetUint64(integer), big.NewFloat(multiplier))
							var scaled uint64
							scaled, err = boundedUint(product)
							value = strconv.FormatUint(scaled, 10)
						}
					}
				}
			} else {
				var a, b float64
				a, err = strconv.ParseFloat(input, 64)
				if err == nil {
					b, err = strconv.ParseFloat(p(0), 64)
					if err == nil && !finiteFloat(a*b) {
						err = fmt.Errorf("multiplier requires a finite result")
					} else if err == nil {
						value = strconv.FormatFloat(a*b, 'g', -1, 64)
					}
				}
			}

		case "TRIM":
			value = strings.Trim(value, p(0))
		case "LTRIM":
			value = strings.TrimLeft(value, p(0))
		case "RTRIM":
			value = strings.TrimRight(value, p(0))
		case "REPLACE", "STR_REPLACE":
			old, replacement := p(0), p(1)
			n, growth := strings.Count(value, old), len(replacement)-len(old)
			if growth > 0 && (len(value) > maxPreprocessBytes || n > (maxPreprocessBytes-len(value))/growth) || growth <= 0 && len(value)+n*growth > maxPreprocessBytes {
				err = fmt.Errorf("replacement exceeds 32 MiB")
			} else {
				value = strings.ReplaceAll(value, old, replacement)
			}
		case "BOOL_TO_DECIMAL":
			switch strings.ToLower(value) {
			case "true", "t", "yes", "y", "on", "up", "running", "enabled", "available", "ok", "master":
				value = "1"
			case "false", "f", "no", "n", "off", "down", "unused", "disabled", "unavailable", "err", "slave":
				value = "0"
			default:
				var f float64
				f, err = strconv.ParseFloat(value, 64)
				if err == nil && !finiteFloat(f) {
					err = fmt.Errorf("boolean conversion requires a finite number")
				}
				if f != 0 {
					value = "1"
				} else {
					value = "0"
				}
			}
		case "OCTAL_TO_DECIMAL", "HEX_TO_DECIMAL":
			base := 8
			if s.Type == "HEX_TO_DECIMAL" {
				base = 16
				value = strings.TrimPrefix(value, "0x")
			}
			var n uint64
			n, err = strconv.ParseUint(value, base, 64)
			value = strconv.FormatUint(n, 10)
		case "REGEX", "VALIDATE_REGEX", "VALIDATE_NOT_REGEX", "ERROR_FIELD_REGEX":
			var groups []string
			groups, err = native.Regex(p(0), value)
			if err == nil {
				matched := len(groups) > 0
				switch s.Type {
				case "VALIDATE_REGEX":
					if !matched {
						err = fmt.Errorf("regular expression did not match")
					}
				case "VALIDATE_NOT_REGEX":
					if matched {
						err = fmt.Errorf("regular expression matched")
					}
				default:
					if !matched {
						if s.Type == "REGEX" {
							err = fmt.Errorf("regular expression did not match")
						}
					} else {
						out := value
						if len(s.Params) < 2 {
							err = fmt.Errorf("regular expression output parameter required")
							break
						}
						if p(1) != "" {
							out, err = config.RegexOutputChecked(p(1), groups)
							if err != nil {
								break
							}
						}
						if s.Type == "ERROR_FIELD_REGEX" {
							if reason := strings.Trim(out, " \t\r\n"); reason != "" {
								err = fmt.Errorf("%s", reason)
							}
						} else {
							value = out
						}
					}
				}
			}
		case "JSONPATH", "ERROR_FIELD_JSON":
			var out string
			if cache != nil {
				out, err = cache.jsonPath(p(0))
			} else {
				out, err = jsonPath(value, p(0))
			}
			if s.Type == "ERROR_FIELD_JSON" {
				if err == nil {
					if out == "" {
						out = "error field is empty"
					}
					err = fmt.Errorf("%s", out)
				} else {
					err = nil
				}
			} else {
				value = out
			}
		case "XMLPATH", "ERROR_FIELD_XML":
			var out string
			out, err = native.XPath(value, p(0))
			if s.Type == "ERROR_FIELD_XML" {
				if err == nil && out != "" {
					err = fmt.Errorf("%s", out)
				}
			} else {
				value = out
			}
		case "VALIDATE_RANGE":
			var f float64
			f, err = strconv.ParseFloat(value, 64)
			if err == nil && !finiteFloat(f) {
				err = fmt.Errorf("range validation requires a finite number")
			}
			if err == nil {
				if p(0) != "" {
					var min float64
					min, err = strconv.ParseFloat(p(0), 64)
					if err == nil && !finiteFloat(min) {
						err = fmt.Errorf("minimum must be finite")
					}
					if err == nil && f < min {
						err = fmt.Errorf("value below minimum")
					}
				}
				if err == nil && p(1) != "" {
					var max float64
					max, err = strconv.ParseFloat(p(1), 64)
					if err == nil && !finiteFloat(max) {
						err = fmt.Errorf("maximum must be finite")
					}
					if err == nil && f > max {
						err = fmt.Errorf("value above maximum")
					}
				}
			}
		case "SIMPLE_CHANGE", "CHANGE_PER_SECOND", "DISCARD_UNCHANGED", "DISCARD_UNCHANGED_HEARTBEAT":
			var raw string
			raw, err = get(key)
			var prev previous
			if err == nil && raw != "" {
				err = json.Unmarshal([]byte(raw), &prev)
			}
			if err == nil {
				next := previous{Value: value, Time: clock, Clock: seconds, NS: ns}
				elapsed := clock - prev.Time
				if prev.Clock != 0 {
					elapsed = float64(seconds-prev.Clock) + float64(ns-prev.NS)/1e9
				}
				switch s.Type {
				case "SIMPLE_CHANGE", "CHANGE_PER_SECOND":
					noRate := s.Type == "CHANGE_PER_SECOND" && elapsed <= 0
					if it.ValueType == "uint" {
						var current, before uint64
						current, err = unsignedValue(value)
						if raw == "" && err == nil {
							discard = true
						} else if err == nil {
							before, err = unsignedValue(prev.Value)
							if current < before || noRate {
								discard = true
							} else if err == nil {
								difference := current - before
								if s.Type == "CHANGE_PER_SECOND" {
									rate := new(big.Float).SetPrec(128).Quo(new(big.Float).SetUint64(difference), big.NewFloat(elapsed))
									difference, err = boundedUint(rate)
								}
								value = strconv.FormatUint(difference, 10)
							}
						}
						break
					}
					var a, b float64
					a, err = strconv.ParseFloat(value, 64)
					if err == nil && !finiteFloat(a) {
						err = fmt.Errorf("change requires a finite value")
					}
					if raw == "" && err == nil {
						discard = true
					} else if err == nil {
						b, err = strconv.ParseFloat(prev.Value, 64)
						if a < b || noRate {
							discard = true
						} else {
							n := a - b
							if s.Type == "CHANGE_PER_SECOND" {
								n /= elapsed
							}
							if err == nil && !finiteFloat(n) {
								err = fmt.Errorf("change requires a finite result")
							} else if err == nil {
								value = strconv.FormatFloat(n, 'g', -1, 64)
							}
						}
					}
				case "DISCARD_UNCHANGED":
					next.compact()
					discard = raw != "" && next.sameValue(prev, value)
				case "DISCARD_UNCHANGED_HEARTBEAT":
					var d float64
					if dur, e := config.Duration(p(0)); e != nil {
						err = e
					} else {
						d = dur.Seconds()
					}
					next.compact()
					discard = raw != "" && elapsed < d && next.sameValue(prev, value)
				}
				change := s.Type == "SIMPLE_CHANGE" || s.Type == "CHANGE_PER_SECOND"
				// A valid counter observation becomes the next baseline even when
				// a reset or nonpositive rate interval suppresses this output.
				if err == nil && (!discard || change || next.Digest != "" && prev.Digest == "") {
					if discard && !change {
						next.Time, next.Clock, next.NS = prev.Time, prev.Clock, prev.NS
					}
					b, _ := json.Marshal(next)
					pending[key] = string(b)
				} else if err == nil {
					pending[key] = raw
				}
			}
		case "JAVASCRIPT":
			if js == nil {
				value, discard, err = native.JavaScript(ctx, p(0), value)
			} else {
				value, discard, err = js.Run(ctx, fmt.Sprintf("%d:%d", it.ID, idx), strconv.FormatInt(it.PreprocessingEpoch, 10), p(0), value)
			}
		case "CSV_TO_JSON":
			value, err = csvToJSON(value, p(0), p(1), p(2) != "0")
		case "CHECK_NOT_SUPPORTED": // handled before the normal-value pipeline
		default:
			err = fmt.Errorf("unsupported preprocessing %s", s.Type)
		}
		if err != nil {
			switch s.OnFail {
			case "discard":
				discard, err = true, nil
			case "value":
				value, discard, err = s.ErrorValue, false, nil
			case "error":
				if s.ErrorValue != "" {
					err = fmt.Errorf("%s", s.ErrorValue)
				}
			}
		}
		if trace != nil {
			trace(s.Type, value, discard, err)
		}
		if err != nil {
			stepFailed = true
			return value, false, err
		}
		if discard {
			return value, true, nil
		}
	}
	if !convert {
		return value, false, nil
	}
	switch it.ValueType {
	case "float":
		f, e := strconv.ParseFloat(strings.Trim(value, " \t\r\n"), 64)
		if e != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return value, false, fmt.Errorf("invalid finite float")
		}
		value = strconv.FormatFloat(f, 'g', -1, 64)
	case "uint":
		value = strings.Trim(value, " \t\r\n")
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			if it.SemanticsVersion == "6.0" {
				return value, false, fmt.Errorf("invalid unsigned integer")
			}
			n, err = unsignedValue(value)
			if err != nil {
				return value, false, err
			}
		}
		value = strconv.FormatUint(n, 10)
	}
	return value, false, nil
}

func finiteFloat(n float64) bool {
	return !math.IsNaN(n) && !math.IsInf(n, 0)
}

func boundedUint(n *big.Float) (uint64, error) {
	if n.Sign() < 0 || n.MantExp(nil) > 64 {
		return 0, fmt.Errorf("unsigned integer overflow")
	}
	value, _ := n.Uint64()
	return value, nil
}

func unsignedValue(value string) (uint64, error) {
	value = strings.Trim(value, " \t\r\n")
	if n, err := strconv.ParseUint(value, 10, 64); err == nil {
		return n, nil
	}
	f, _, err := big.ParseFloat(value, 10, 256, big.ToZero)
	if err != nil || f.Sign() < 0 || f.IsInf() || f.MantExp(nil) > 65 {
		return 0, fmt.Errorf("invalid unsigned integer")
	}
	integer, _ := f.Int(nil)
	if integer.Sign() < 0 || integer.BitLen() > 64 {
		return 0, fmt.Errorf("unsigned integer overflow")
	}
	return integer.Uint64(), nil
}
