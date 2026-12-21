//go:build limits

package limits

func MedianInt64(values []int64) int64 { return medianInt64(values) }

func MedianFloat(values []float64) float64 { return medianFloat(values) }
