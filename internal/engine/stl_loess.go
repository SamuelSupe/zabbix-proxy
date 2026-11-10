package engine

import (
	"context"
	"fmt"
	"math"
)

// Local polynomial regression uses tricube distance weights. Coordinates are
// zero-based, including -1 and n for seasonal endpoint extrapolation.
func stlLocal(y []float64, n, span, degree, x, left, right int, weights []float64) (float64, bool) {
	radius := float64(max(x-left, right-x))
	if span > n {
		radius += float64(span - n)
	}
	total := 0.0
	for i := left; i <= right; i++ {
		distance := math.Abs(float64(i - x))
		weight := 0.0
		if distance <= .001*radius {
			weight = 1
		} else if distance <= .999*radius {
			weight = math.Pow(1-math.Pow(distance/radius, 3), 3)
		}
		weights[i] = weight
		total += weight
	}
	if total <= 0 {
		return 0, false
	}
	for i := left; i <= right; i++ {
		weights[i] /= total
	}
	if radius > 0 && degree > 0 {
		center := 0.0
		for i := left; i <= right; i++ {
			center = math.FMA(weights[i], float64(i+1), center)
		}
		variance := 0.0
		for i := left; i <= right; i++ {
			variance = math.FMA(weights[i], math.Pow(float64(i+1)-center, 2), variance)
		}
		if math.Sqrt(variance) > .001*float64(n-1) {
			slope := (float64(x+1) - center) / variance
			for i := left; i <= right; i++ {
				weights[i] *= math.FMA(slope, float64(i+1)-center, 1)
			}
		}
	}
	result := 0.0
	for i := left; i <= right; i++ {
		result = math.FMA(weights[i], y[i], result)
	}
	return result, true
}

func stlSmooth(y []float64, n, span, degree, jump int, out, weights []float64) {
	if n < 2 {
		out[0] = y[0]
		return
	}
	jump = min(jump, n-1)
	left, right := 0, n-1
	fit := func(x int) float64 {
		value, ok := stlLocal(y, n, span, degree, x, left, right, weights)
		if !ok {
			return y[x]
		}
		return value
	}
	for i := 0; i < n; i += jump {
		if span < n {
			left = max(0, min(i-(span-1)/2, n-span))
			right = left + span - 1
		}
		out[i] = fit(i)
	}
	if jump == 1 {
		return
	}
	for i := 0; i < n-jump; i += jump {
		delta := (out[i+jump] - out[i]) / float64(jump)
		for j := i + 1; j < i+jump; j++ {
			out[j] = math.FMA(delta, float64(j-i), out[i])
		}
	}
	last := (n - 1) / jump * jump
	if last != n-1 {
		out[n-1] = fit(n - 1)
		// The qualified reference updates a single tail cell and retains the other
		// cells across inner passes. Conventional interpolation changes its results.
		if last != n-2 {
			delta := (out[n-1] - out[last]) / float64(n-1-last)
			for i := last + 1; i < n-1; i++ {
				out[last+1] = math.FMA(delta, float64(i-last), out[last])
			}
		}
	}
}
func stlMovingAverage(input []float64, n, width int, output []float64) {
	sum := 0.0
	for _, value := range input[:width] {
		sum += value
	}
	output[0] = sum / float64(width)
	for i := 1; i < n-width+1; i++ {
		sum = sum - input[i-1] + input[i+width-1]
		output[i] = sum / float64(width)
	}
}
func decomposeSTL(ctx context.Context, values []float64, frequency, span int) (trend, seasonal, remainder []float64, err error) {
	n := len(values)
	if frequency < 2 || n <= 2*frequency || n > 100000 {
		return nil, nil, nil, fmt.Errorf("STL requires more than two complete seasons and at most 100000 hours")
	}
	if span == 0 {
		span = 10*n + 1
	}
	seasonalJump := (span + 9) / 10
	nextOdd := func(value int) int {
		if value%2 == 0 {
			value++
		}
		return value
	}
	trendSpan := nextOdd(int(math.Ceil(1.5 * float64(frequency) / (1 - 1.5/float64(span)))))
	trendJump := (trendSpan + 9) / 10
	lowSpan := nextOdd(frequency)
	lowJump := (lowSpan + 9) / 10
	span = nextOdd(max(3, span))
	trendSpan = max(3, trendSpan)
	lowSpan = max(3, lowSpan)
	trend = make([]float64, n)
	seasonal = make([]float64, n)
	remainder = make([]float64, n)
	work := make([][]float64, 5)
	for i := range work {
		work[i] = make([]float64, n+2*frequency)
	}
	for pass := 0; pass < 2; pass++ {
		if err = ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		for i, value := range values {
			work[0][i] = value - trend[i]
		}
		for phase := 0; phase < frequency; phase++ {
			if phase%64 == 0 {
				if err = ctx.Err(); err != nil {
					return nil, nil, nil, err
				}
			}
			count := (n-1-phase)/frequency + 1
			for i := 0; i < count; i++ {
				work[2][i] = work[0][phase+i*frequency]
			}
			stlSmooth(work[2], count, span, 0, seasonalJump, work[3][1:], seasonal)
			left, ok := stlLocal(work[2], count, span, 0, -1, 0, min(span, count)-1, seasonal)
			if !ok {
				left = work[3][1]
			}
			work[3][0] = left
			right, ok := stlLocal(work[2], count, span, 0, count, max(0, count-span), count-1, seasonal)
			if !ok {
				right = work[3][count]
			}
			work[3][count+1] = right
			for i := 0; i < count+2; i++ {
				work[1][phase+i*frequency] = work[3][i]
			}
		}
		stlMovingAverage(work[1], n+2*frequency, frequency, work[2])
		stlMovingAverage(work[2], n+frequency+1, frequency, work[0])
		stlMovingAverage(work[0], n+2, 3, work[2])
		stlSmooth(work[2], n, lowSpan, 1, lowJump, work[0], work[4])
		for i := range values {
			seasonal[i] = work[1][frequency+i] - work[0][i]
			work[0][i] = values[i] - seasonal[i]
		}
		stlSmooth(work[0], n, trendSpan, 1, trendJump, trend, work[2])
	}
	for i, value := range values {
		remainder[i] = value - trend[i] - seasonal[i]
		if math.IsNaN(remainder[i]) || math.IsInf(remainder[i], 0) {
			return nil, nil, nil, fmt.Errorf("STL numerical overflow")
		}
	}
	return trend, seasonal, remainder, nil
}
