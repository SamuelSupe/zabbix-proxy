package engine

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

func histogramQuantile(values []val) val {
	if len(values) == 2 && values[1].vector {
		values = append([]val{values[0]}, values[1].vec...)
	}
	if len(values) < 5 || len(values)%2 != 1 {
		return val{}
	}
	for _, v := range values {
		if !v.known || v.vector {
			return val{}
		}
	}
	q, ok := numeric(values[0])
	if !ok || q < 0 || q > 1 {
		return val{}
	}
	type bucket struct{ bound, count float64 }
	buckets := make([]bucket, 0, (len(values)-1)/2)
	for i := 1; i < len(values); i += 2 {
		bound, err := strconv.ParseFloat(valueString(values[i]), 64)
		count, good := numeric(values[i+1])
		if err != nil || math.IsNaN(bound) || math.IsInf(bound, -1) || !good || count < 0 {
			return val{}
		}
		buckets = append(buckets, bucket{bound, count})
	}
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].bound < buckets[j].bound })
	merged := buckets[:0]
	for _, b := range buckets {
		if len(merged) > 0 && merged[len(merged)-1].bound == b.bound {
			merged[len(merged)-1].count += b.count
		} else {
			merged = append(merged, b)
		}
	}
	buckets = merged
	if len(buckets) < 2 || !math.IsInf(buckets[len(buckets)-1].bound, 1) {
		return val{}
	}
	for i := 1; i < len(buckets); i++ {
		if buckets[i].count < buckets[i-1].count {
			buckets[i].count = buckets[i-1].count
		}
	}
	total := buckets[len(buckets)-1].count
	if !finiteFloat(total) {
		return val{}
	}
	if total == 0 {
		return num(-1)
	}
	rank := q * total
	for i, b := range buckets[:len(buckets)-1] {
		if b.count < rank {
			continue
		}
		start, count := 0.0, b.count
		if i > 0 {
			start = buckets[i-1].bound
			count -= buckets[i-1].count
			rank -= buckets[i-1].count
		} else if b.bound <= 0 {
			return num(b.bound)
		}
		if count == 0 {
			return num(start)
		}
		f := rank / count
		return num(start*(1-f) + b.bound*f)
	}
	return num(buckets[len(buckets)-2].bound)
}

func histogramBoundary(text string) (val, bool) {
	text = strings.Trim(text, "\"")
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, -1) {
		return val{}, false
	}
	// The final +Inf bound is a boundary, not a non-finite arithmetic result.
	return val{n: n, known: true}, true
}
