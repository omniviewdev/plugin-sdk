package privacy

import "time"

// Count buckets (registry attribute omniview.count_bucket).
const (
	Count0        = "0"
	Count1        = "1"
	Count2to10    = "2-10"
	Count11to50   = "11-50"
	Count51to200  = "51-200"
	Count201to1k  = "201-1000"
	CountOver1000 = "1001+"
)

// Count bucket upper bounds (inclusive).
const (
	countMax2to10   = 10
	countMax11to50  = 50
	countMax51to200 = 200
	countMax201to1k = 1000
)

// CountBuckets lists the count buckets in ascending order.
func CountBuckets() []string {
	return []string{Count0, Count1, Count2to10, Count11to50, Count51to200, Count201to1k, CountOver1000}
}

// Bucket maps a count to the contract's buckets:
// 0 | 1 | 2-10 | 11-50 | 51-200 | 201-1000 | 1001+. Negative counts map to "0".
func Bucket(n int64) string {
	switch {
	case n <= 0:
		return Count0
	case n == 1:
		return Count1
	case n <= countMax2to10:
		return Count2to10
	case n <= countMax11to50:
		return Count11to50
	case n <= countMax51to200:
		return Count51to200
	case n <= countMax201to1k:
		return Count201to1k
	default:
		return CountOver1000
	}
}

// numDurationBuckets is the number of duration buckets.
const numDurationBuckets = 10

// DurationBuckets lists the duration buckets (omniview.duration_bucket) in
// ascending order. Upper bounds are exclusive.
func DurationBuckets() []string {
	labels := durationLabels()
	return labels[:]
}

// durationLabels returns the duration bucket labels as an array, so
// DurationBucket does not allocate.
func durationLabels() [numDurationBuckets]string {
	return [numDurationBuckets]string{
		"lt10ms", "10-50ms", "50-100ms", "100-250ms", "250-500ms",
		"500ms-1s", "1-2.5s", "2.5-5s", "5-10s", "10s+",
	}
}

// durationBounds are the exclusive upper bounds of all but the last duration bucket.
func durationBounds() [numDurationBuckets - 1]time.Duration {
	return [numDurationBuckets - 1]time.Duration{
		10 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond,
		500 * time.Millisecond, time.Second, 2500 * time.Millisecond, 5 * time.Second, 10 * time.Second,
	}
}

// DurationBucket maps a duration to a coarse bucket label. Use it for span
// attributes and events; metrics should record the raw value into a histogram.
func DurationBucket(d time.Duration) string {
	labels := durationLabels()
	for i, b := range durationBounds() {
		if d < b {
			return labels[i]
		}
	}
	return labels[numDurationBuckets-1]
}
