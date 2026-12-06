// Package proptest provides a zero-dependency, deterministic seeded
// property-based testing harness with shrinking for randomized bug regression
// suites across zabbix-proxy packages.
package proptest

import (
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Gen holds a seeded PRNG for generating randomized test inputs.
type Gen struct {
	R *rand.Rand
}

func seedFor(name string) uint64 {
	if raw := os.Getenv("PROPTEST_SEED"); raw != "" {
		if s, err := strconv.ParseUint(raw, 10, 64); err == nil {
			return s
		}
	}
	h := fnv.New64a()
	h.Write([]byte(name))
	return h.Sum64()
}

// Check runs trials randomized executions of prop with a deterministic seed
// derived from t.Name() (overridable via PROPTEST_SEED).
func Check(t *testing.T, trials int, prop func(t *testing.T, g *Gen)) {
	t.Helper()
	seed := seedFor(t.Name())
	g := &Gen{R: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
	for i := range trials {
		if t.Failed() {
			t.Logf("proptest failed on trial %d/%d (seed=%d; replay with PROPTEST_SEED=%d)", i, trials, seed, seed)
			return
		}
		prop(t, g)
		if t.Failed() {
			t.Logf("proptest failed on trial %d/%d (seed=%d; replay with PROPTEST_SEED=%d)", i+1, trials, seed, seed)
			return
		}
	}
}

// CheckShrink runs trials randomized executions and greedily shrinks any failing
// input to a minimal counterexample.
func CheckShrink[T any](t *testing.T, trials int, gen func(*Gen) T, shrink func(T) []T, pred func(T) error) {
	t.Helper()
	seed := seedFor(t.Name())
	g := &Gen{R: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
	for i := range trials {
		val := gen(g)
		err := pred(val)
		if err == nil {
			continue
		}
		minVal, minErr := val, err
		if shrink != nil {
			for step := 0; step < 64; step++ {
				shrunk := false
				for _, cand := range shrink(minVal) {
					if cerr := pred(cand); cerr != nil {
						minVal, minErr = cand, cerr
						shrunk = true
						break
					}
				}
				if !shrunk {
					break
				}
			}
		}
		t.Fatalf("proptest counterexample on trial %d/%d (seed=%d): %v\ninput: %#v", i+1, trials, seed, minErr, minVal)
	}
}

func (g *Gen) Bool() bool                { return g.R.IntN(2) == 1 }
func (g *Gen) IntN(n int) int            { return g.R.IntN(n) }
func (g *Gen) IntRange(lo, hi int) int   { return lo + g.R.IntN(hi-lo+1) }
func (g *Gen) Int64Range(lo, hi int64) int64 {
	if hi <= lo {
		return lo
	}
	return lo + int64(g.R.Uint64N(uint64(hi-lo)+1))
}
func (g *Gen) Uint64() uint64 { return g.R.Uint64() }

func Pick[T any](g *Gen, xs ...T) T { return xs[g.R.IntN(len(xs))] }

func (g *Gen) Bytes(minLen, maxLen int) []byte {
	n := g.IntRange(minLen, maxLen)
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(g.R.Uint32())
	}
	return b
}

func (g *Gen) Ident(minLen, maxLen int) string {
	const alpha = "abcdefghijklmnopqrstuvwxyz0123456789_-"
	n := g.IntRange(minLen, maxLen)
	var b strings.Builder
	b.Grow(n)
	b.WriteByte(alpha[g.R.IntN(26)])
	for i := 1; i < n; i++ {
		b.WriteByte(alpha[g.R.IntN(len(alpha))])
	}
	return b.String()
}

var adversarialTokens = []string{
	"a", "0", " ", "\t", "\n", "\r", `"`, `'`, `\`, `\\`, `/`, `[`, `]`, `{`, `}`,
	",", ":", ";", "=", "+", "%", "&", "?", "#", "<redacted>", "redacted",
	"{$SECRET}", "{#MACRO}", `\u006c`, "中文", "🚀", "\x00",
}

func (g *Gen) String(minLen, maxLen int) string {
	n := g.IntRange(minLen, maxLen)
	var b strings.Builder
	for b.Len() < n {
		if g.R.IntN(3) == 0 {
			b.WriteString(adversarialTokens[g.R.IntN(len(adversarialTokens))])
		} else {
			b.WriteByte(byte(0x20 + g.R.IntN(95)))
		}
	}
	return b.String()
}

// Secret generates adversarial secret values (URL-special chars, quotes,
// substrings/superstrings of "<redacted>", high-entropy tokens, etc.).
func (g *Gen) Secret() string {
	switch g.R.IntN(5) {
	case 0:
		return "sec+" + g.Ident(6, 12) + "/%&=?" + g.Ident(3, 6)
	case 1:
		return `sec"` + g.Ident(4, 8) + `\end`
	case 2:
		return "pre<redacted>" + g.Ident(4, 8)
	case 3:
		return "tok_" + fmt.Sprintf("%x", g.R.Uint64())
	default:
		return "pw:" + g.Ident(8, 16) + "#1"
	}
}

func (g *Gen) Float64() float64 {
	switch g.R.IntN(6) {
	case 0:
		return 0
	case 1:
		return float64(g.Int64Range(-1000, 1000))
	case 2:
		return g.R.Float64() * 1e6
	case 3:
		return -g.R.Float64() * 1e-3
	case 4:
		return math.Pow10(g.IntRange(-6, 9)) * (g.R.Float64()*2 - 1)
	default:
		return float64(g.IntRange(-50, 50)) + 0.5
	}
}

func ShrinkString(s string) []string {
	if len(s) == 0 {
		return nil
	}
	out := []string{""}
	if len(s) > 1 {
		out = append(out, s[:len(s)/2], s[len(s)/2:], s[:len(s)-1], s[1:])
	}
	return out
}

func ShrinkBytes(b []byte) []byte { return b[:len(b)/2] }
