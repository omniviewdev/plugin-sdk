package privacy

import (
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// maxExpBuckets is the most buckets a merged exponential histogram keeps on
// each side of zero, the OpenTelemetry SDK's default MaxSize. A merge that
// would need more lowers the scale until it fits.
const maxExpBuckets = 160

// mergeExpHistograms filters exponential histogram point attributes and adds
// up the points that end up with the same attributes, at the coarser of their
// scales. A point whose zero threshold differs from the first one's cannot be
// added and is dropped as an invalid value.
func mergeExpHistograms[N int64 | float64](e *PolicyMetricExporter, name string,
	in []metricdata.ExponentialHistogramDataPoint[N]) []metricdata.ExponentialHistogramDataPoint[N] {
	out := make([]metricdata.ExponentialHistogramDataPoint[N], 0, len(in))
	at := make(map[attribute.Distinct]int, len(in))
	for _, p := range in {
		p.Attributes = e.pointAttrs(name, p.Attributes)
		p.Exemplars = exemplars(p.Exemplars)
		i, ok := at[p.Attributes.Equivalent()]
		if !ok {
			// Own the slices (merging rewrites them, and the reader reuses its own),
			// and hold a single point to the bucket limit too: a view may allow more.
			var none metricdata.ExponentialBucket
			scale := p.Scale
			for scale > minExpScale &&
				(!fits(p.PositiveBucket, p.Scale, none, p.Scale, scale) || !fits(p.NegativeBucket, p.Scale, none, p.Scale, scale)) {
				scale--
			}
			p.PositiveBucket = addBuckets(p.PositiveBucket, p.Scale, none, p.Scale, scale)
			p.NegativeBucket = addBuckets(p.NegativeBucket, p.Scale, none, p.Scale, scale)
			p.Scale = scale
			at[p.Attributes.Equivalent()] = len(out)
			out = append(out, p)
			continue
		}
		into := &out[i]
		if into.ZeroThreshold != p.ZeroThreshold {
			e.drop(DropInvalidValue, &e.attrsInvalid, 1)
			continue
		}
		scale := min(into.Scale, p.Scale)
		for scale > minExpScale &&
			(!fits(into.PositiveBucket, into.Scale, p.PositiveBucket, p.Scale, scale) ||
				!fits(into.NegativeBucket, into.Scale, p.NegativeBucket, p.Scale, scale)) {
			scale--
		}
		into.PositiveBucket = addBuckets(into.PositiveBucket, into.Scale, p.PositiveBucket, p.Scale, scale)
		into.NegativeBucket = addBuckets(into.NegativeBucket, into.Scale, p.NegativeBucket, p.Scale, scale)
		into.Scale = scale
		into.ZeroCount += p.ZeroCount
		into.Count += p.Count
		into.Sum += p.Sum
		into.Min = minExtrema(into.Min, p.Min)
		into.Max = maxExtrema(into.Max, p.Max)
		into.StartTime = earliest(into.StartTime, p.StartTime)
		into.Time = latest(into.Time, p.Time)
		into.Exemplars = append(into.Exemplars, p.Exemplars...)
	}
	return out
}

// minExpScale is the lowest scale OpenTelemetry defines.
const minExpScale = -10

// indexRange is the first and last bucket index a bucket list covers; ok is
// false when the list holds no counts.
type indexRange struct {
	lo, hi int32
	ok     bool
}

// join returns the smallest range that covers r and o.
func (r indexRange) join(o indexRange) indexRange {
	switch {
	case !r.ok:
		return o
	case !o.ok:
		return r
	}
	return indexRange{lo: min(r.lo, o.lo), hi: max(r.hi, o.hi), ok: true}
}

// span returns the indexes b covers once moved from scale from to scale to.
func span(b metricdata.ExponentialBucket, from, to int32) indexRange {
	first, last := -1, -1
	for i, c := range b.Counts {
		if c == 0 {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
	}
	if first < 0 {
		return indexRange{}
	}
	d := from - to
	return indexRange{lo: (b.Offset + int32(first)) >> d, hi: (b.Offset + int32(last)) >> d, ok: true}
}

// fits reports whether a and b together need at most maxExpBuckets buckets
// at scale to.
func fits(a metricdata.ExponentialBucket, as int32, b metricdata.ExponentialBucket, bs, to int32) bool {
	r := span(a, as, to).join(span(b, bs, to))
	return !r.ok || r.width() <= maxExpBuckets
}

// width is how many buckets r covers. It is computed in 64 bits: indexes far
// apart at a fine scale overflow an int32 difference.
func (r indexRange) width() int64 { return int64(r.hi) - int64(r.lo) + 1 }

// addBuckets moves a and b to scale to and adds them. Bucket i at scale s
// covers bucket i>>d at scale s-d.
func addBuckets(a metricdata.ExponentialBucket, as int32, b metricdata.ExponentialBucket, bs,
	to int32) metricdata.ExponentialBucket {
	r := span(a, as, to).join(span(b, bs, to))
	if !r.ok {
		return metricdata.ExponentialBucket{}
	}
	out := metricdata.ExponentialBucket{Offset: r.lo, Counts: make([]uint64, r.width())}
	add := func(src metricdata.ExponentialBucket, from int32) {
		d := from - to
		for i, c := range src.Counts {
			if c != 0 {
				out.Counts[((src.Offset+int32(i))>>d)-r.lo] += c
			}
		}
	}
	add(a, as)
	add(b, bs)
	return out
}
