package engine

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func init() { functions["forecast"] = true; functions["timeleft"] = true }

type predictionOptions struct {
	fit, mode string
	degree    int
	argument  float64
}

func predictionParameters(fn string, args []string) (predictionOptions, error) {
	o := predictionOptions{fit: "linear", mode: "value", degree: 1}
	max := 5
	if fn == "timeleft" {
		max = 4
	}
	if len(args) < 3 || len(args) > max || args[1] == "" {
		return o, fmt.Errorf("%s requires an explicit history range and numeric argument", fn)
	}
	if len(args) > 3 && argumentString(args[3]) != "" {
		o.fit = argumentString(args[3])
	}
	switch o.fit {
	case "linear", "exponential", "logarithmic", "power":
	case "polynomial1", "polynomial2", "polynomial3", "polynomial4", "polynomial5", "polynomial6":
		o.degree = int(o.fit[len(o.fit)-1] - '0')
	default:
		return o, fmt.Errorf("invalid predictive fit %q", o.fit)
	}
	if len(args) > 4 && argumentString(args[4]) != "" {
		o.mode = argumentString(args[4])
	}
	switch o.mode {
	case "value", "min", "max", "delta", "avg":
	default:
		return o, fmt.Errorf("invalid forecast mode %q", o.mode)
	}
	if fn == "forecast" {
		text := argumentString(args[2])
		digits := strings.TrimPrefix(text, "-")
		if len(digits) > 0 && strings.ContainsRune("smhdw", rune(digits[len(digits)-1])) {
			digits = digits[:len(digits)-1]
		}
		if _, err := strconv.ParseUint(digits, 10, 64); err != nil {
			return o, fmt.Errorf("invalid forecast horizon")
		}
		d, e := config.Duration(text)
		if e != nil || d%time.Second != 0 || d/time.Second > math.MaxInt32 || d/time.Second < math.MinInt32 {
			return o, fmt.Errorf("forecast horizon must be signed whole seconds")
		}
		o.argument = d.Seconds()
	} else {
		tree, e := parseExpression(argumentString(args[2]))
		if e != nil || tree.op != "" && !(tree.op == "neg" && tree.left != nil && tree.left.op == "") {
			return o, fmt.Errorf("timeleft requires a numeric threshold")
		}
		v := tree.eval(func(string, []string) val { return val{} })
		if !v.known || v.str || v.vector {
			return o, fmt.Errorf("invalid threshold")
		}
		o.argument = v.n
		if (o.fit == "exponential" || o.fit == "power") && o.argument <= 0 {
			return o, fmt.Errorf("exponential and power thresholds must be positive")
		}
	}
	return o, nil
}

type predictionModel struct {
	fit           string
	coeff         []float64
	center, scale float64
}

func polynomialValue(c []float64, x float64) float64 {
	v := 0.0
	for i := len(c) - 1; i >= 0; i-- {
		v = v*x + c[i]
	}
	return v
}
func (m predictionModel) value(t float64) float64 {
	switch m.fit {
	case "linear", "polynomial1":
		return math.FMA(m.coeff[1], t-m.center, m.coeff[0])
	case "exponential":
		return math.Exp(math.FMA(m.coeff[1], t-m.center, m.coeff[0]))
	case "logarithmic":
		return math.FMA(m.coeff[1], math.Log(t)-m.center, m.coeff[0])
	case "power":
		if m.center != 0 {
			return math.Exp(math.FMA(m.coeff[1], math.Log(t)-m.center, m.coeff[0]))
		}
		return math.Exp(m.coeff[0]) * math.Pow(t, m.coeff[1])
	}
	return polynomialValue(m.coeff, (t-m.center)/m.scale)
}

// Higher-degree fits normalize time and use a small QR system to avoid squaring
// the condition number. Degree is at most six; memory is O(samples*7).
func fitPrediction(ts, ys []float64, o predictionOptions) (predictionModel, bool) {
	m := predictionModel{fit: o.fit, scale: 1}
	degree := 1
	if strings.HasPrefix(o.fit, "polynomial") {
		degree = o.degree
	}
	if len(ts) <= degree {
		return m, false
	}
	xs := append([]float64(nil), ts...)
	values := append([]float64(nil), ys...)
	for i := range xs {
		if o.fit == "logarithmic" || o.fit == "power" {
			xs[i] = math.Log(xs[i])
		}
		if o.fit == "exponential" || o.fit == "power" {
			if values[i] <= 0 {
				return m, false
			}
			values[i] = math.Log(values[i])
		}
		if math.IsNaN(xs[i]) || math.IsInf(xs[i], 0) || math.IsNaN(values[i]) || math.IsInf(values[i], 0) {
			return m, false
		}
		m.center += xs[i] / float64(len(xs))
	}
	if degree == 1 {
		// Explicit fused arithmetic preserves the reference's near-flat slopes
		// across Go architectures; rounding them to zero changes timeleft.
		var sum, sumSquares, total, cross float64
		for i, x := range xs {
			sum += x
			sumSquares = math.FMA(x, x, sumSquares)
			total += values[i]
			cross = math.FMA(x, values[i], cross)
		}
		n := float64(len(xs))
		det := math.FMA(n, sumSquares, -sum*sum)
		if !finiteFloat(det) {
			return m, false
		}
		if det <= n*sumSquares*1e-14 {
			// Center closely spaced timestamps before fitting the slope.
			ymean := total / n
			var variance, covariance float64
			for i, x := range xs {
				dx := x - m.center
				variance = math.FMA(dx, dx, variance)
				covariance = math.FMA(dx, values[i]-ymean, covariance)
			}
			if variance == 0 {
				return m, false
			}
			m.coeff = []float64{ymean, covariance / variance}
			if !finiteFloat(m.coeff[0]) || !finiteFloat(m.coeff[1]) {
				return m, false
			}
			return m, true
		}
		a, b, d := sumSquares/det, -sum/det, n/det
		m.center = 0
		m.scale = 1
		m.coeff = []float64{math.FMA(b, cross, a*total), math.FMA(d, cross, b*total)}
		if !finiteFloat(m.coeff[0]) || !finiteFloat(m.coeff[1]) {
			return m, false
		}
		return m, true
	}
	m.scale = 0
	for _, x := range xs {
		m.scale = math.Max(m.scale, math.Abs(x-m.center))
	}
	if m.scale == 0 {
		return m, false
	}
	q := make([][]float64, degree+1)
	upper := make([][]float64, degree+1)
	rhs := make([]float64, degree+1)
	for j := 0; j <= degree; j++ {
		q[j] = make([]float64, len(xs))
		upper[j] = make([]float64, degree+1)
		for i, x := range xs {
			q[j][i] = math.Pow((x-m.center)/m.scale, float64(j))
		}
		// Reorthogonalization protects degree-six fits and clustered timestamps.
		for pass := 0; pass < 2; pass++ {
			for k := 0; k < j; k++ {
				dot := 0.0
				for i, v := range q[j] {
					dot += v * q[k][i]
				}
				upper[k][j] += dot
				for i := range q[j] {
					q[j][i] -= dot * q[k][i]
				}
			}
		}
		norm := 0.0
		for _, v := range q[j] {
			norm = math.Hypot(norm, v)
		}
		if norm < 1e-13 {
			return m, false
		}
		upper[j][j] = norm
		for i := range q[j] {
			q[j][i] /= norm
			rhs[j] += q[j][i] * values[i]
		}
	}
	m.coeff = make([]float64, degree+1)
	for j := degree; j >= 0; j-- {
		v := rhs[j]
		for k := j + 1; k <= degree; k++ {
			v -= upper[j][k] * m.coeff[k]
		}
		m.coeff[j] = v / upper[j][j]
		if !finiteFloat(m.coeff[j]) {
			return m, false
		}
	}
	return m, true
}
func derivative(c []float64) []float64 {
	out := make([]float64, len(c)-1)
	for i := range out {
		out[i] = float64(i+1) * c[i+1]
	}
	return out
}

// Real roots are isolated between derivative roots, including tangencies. The
// recursive degree decreases each time; no unbounded Newton iteration is used.
func polynomialRoots(c []float64, left, right float64) []float64 {
	for len(c) > 1 && c[len(c)-1] == 0 {
		c = c[:len(c)-1]
	}
	if len(c) < 2 || left > right {
		return nil
	}
	if len(c) == 2 {
		x := -c[0] / c[1]
		if x >= left && x <= right {
			return []float64{x}
		}
		return nil
	}
	critical := polynomialRoots(derivative(c), left, right)
	bounds := append([]float64{left}, critical...)
	bounds = append(bounds, right)
	var roots []float64
	nearZero := func(x, y float64) bool {
		scale := 0.0
		for i := len(c) - 1; i >= 0; i-- {
			scale = scale*math.Abs(x) + math.Abs(c[i])
		}
		return math.Abs(y) <= 1e-11*math.Max(1, scale)
	}
	for _, x := range bounds {
		if nearZero(x, polynomialValue(c, x)) {
			roots = append(roots, x)
		}
	}
	for i := 1; i < len(bounds); i++ {
		a, b := bounds[i-1], bounds[i]
		fa, fb := polynomialValue(c, a), polynomialValue(c, b)
		if math.IsNaN(fa) || math.IsNaN(fb) || fa == 0 || fb == 0 || math.Signbit(fa) == math.Signbit(fb) {
			continue
		}
		for n := 0; n < 256; n++ {
			mid := a/2 + b/2
			if mid == a || mid == b {
				break
			}
			fm := polynomialValue(c, mid)
			if fm == 0 {
				a = mid
				b = mid
				break
			}
			if math.Signbit(fa) == math.Signbit(fm) {
				a = mid
				fa = fm
			} else {
				b = mid
			}
		}
		roots = append(roots, a/2+b/2)
	}
	sort.Float64s(roots)
	out := roots[:0]
	for _, x := range roots {
		if len(out) == 0 || math.Abs(x-out[len(out)-1]) > 1e-8*math.Max(1, math.Abs(x)) {
			out = append(out, x)
		}
	}
	return out
}
func (m predictionModel) forecast(now, horizon float64, mode string) float64 {
	if mode == "value" {
		return m.value(now + horizon)
	}
	if horizon == 0 {
		if mode == "delta" {
			return 0
		}
		return m.value(now)
	}
	if mode == "avg" {
		a, b := m.coeff[0]-m.coeff[1]*m.center/m.scale, m.coeff[1]/m.scale
		switch m.fit {
		case "linear":
			return (m.value(now) + m.value(now+horizon)) / 2
		case "exponential":
			delta := b * horizon
			if delta == 0 {
				return m.value(now)
			}
			return m.value(now) * math.Expm1(delta) / delta
		case "logarithmic":
			return m.value(now+horizon) + b*(math.Log1p(horizon/now)*now/horizon-1)
		case "power":
			if b == -1 {
				return math.Exp(a) * math.Log1p(horizon/now) / horizon
			}
			return (m.value(now+horizon)*(now+horizon) - m.value(now)*now) / horizon / (b + 1)
		}
		integral := func(t float64) float64 {
			x := (t - m.center) / m.scale
			sum := 0.0
			for i, v := range m.coeff {
				sum += v * math.Pow(x, float64(i+1)) / float64(i+1)
			}
			return sum * m.scale
		}
		return (integral(now+horizon) - integral(now)) / horizon
	}
	low, high := math.Min(now, now+horizon), math.Max(now, now+horizon)
	lo, hi := math.Min(m.value(low), m.value(high)), math.Max(m.value(low), m.value(high))
	if strings.HasPrefix(m.fit, "polynomial") {
		for _, x := range polynomialRoots(derivative(m.coeff), (low-m.center)/m.scale, (high-m.center)/m.scale) {
			v := polynomialValue(m.coeff, x)
			lo = math.Min(lo, v)
			hi = math.Max(hi, v)
		}
	}
	switch mode {
	case "min":
		return lo
	case "max":
		return hi
	case "delta":
		return hi - lo
	}
	return math.NaN()
}
func (m predictionModel) timeleft(now, threshold float64) float64 {
	if m.value(now) == threshold {
		return 0
	}
	if strings.HasPrefix(m.fit, "polynomial") {
		c := append([]float64(nil), m.coeff...)
		c[0] -= threshold
		last := len(c) - 1
		for last > 0 && c[last] == 0 {
			last--
		}
		if last == 0 {
			return math.MaxFloat64
		}
		c = c[:last+1]
		bound := 1.0
		for _, v := range c[:last] {
			bound = math.Max(bound, 1+math.Abs(v/c[last]))
		}
		if !finiteFloat(bound) {
			return math.NaN()
		}
		left := (now - m.center) / m.scale
		for _, x := range polynomialRoots(c, math.Max(left, -bound), bound) {
			t := x*m.scale + m.center
			if t >= now {
				return t - now
			}
		}
		return math.MaxFloat64
	}
	target := threshold
	if m.fit == "exponential" || m.fit == "power" {
		target = math.Log(target)
	}
	if m.coeff[1] == 0 {
		if math.IsNaN(target) {
			return math.NaN()
		}
		if target == m.coeff[0] {
			return 0
		}
		return math.MaxFloat64
	}
	t := (target-m.coeff[0])/m.coeff[1]*m.scale + m.center
	if m.fit == "logarithmic" || m.fit == "power" {
		t = math.Exp(t)
	}
	remaining := t - now
	if remaining < 0 || math.IsInf(remaining, 1) {
		return math.MaxFloat64
	}
	return remaining
}
func predictiveValue(fn string, args []string, samples []store.Sample, clock, ns int64, profile string) val {
	limit := math.MaxFloat64
	if profile == "6.0" {
		limit = 1e12 - 1e-4
	}
	o, err := predictionParameters(fn, args)
	if err != nil {
		return val{}
	}
	if len(samples) == 0 {
		return num(-1)
	}
	xs, ys := make([]float64, len(samples)), make([]float64, len(samples))
	zero := samples[len(samples)-1]
	for i, s := range samples {
		if s.Type != "uint" && s.Type != "float" {
			return val{}
		}
		ys[i], err = strconv.ParseFloat(s.Value, 64)
		if err != nil {
			return val{}
		}
		xs[i] = float64(s.Clock-zero.Clock) + float64(s.NS-zero.NS+1)/1e9
	}
	if len(samples) == 1 {
		if fn == "timeleft" {
			if ys[0] == o.argument {
				return num(0)
			}
			return num(limit)
		}
		if o.mode == "delta" {
			return num(0)
		}
		return num(ys[0])
	}
	model, ok := fitPrediction(xs, ys, o)
	if !ok {
		return num(-1)
	}
	now := float64(clock-zero.Clock) + float64(ns-zero.NS+1)/1e9
	var result float64
	if fn == "forecast" {
		result = model.forecast(now, o.argument, o.mode)
	} else {
		result = model.timeleft(now, o.argument)
	}
	if math.IsNaN(result) {
		return num(-1)
	}
	if math.IsInf(result, 1) {
		result = math.MaxFloat64
	}
	if math.IsInf(result, -1) {
		result = -math.MaxFloat64
	}
	return num(math.Max(-limit, math.Min(limit, result)))
}
