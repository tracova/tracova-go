package tracova

import (
	"math"
	"strconv"
)

// histogram counts values in buckets whose width grows with the value, as
// OpenTelemetry's exponential histogram: any range fits, without choosing
// bounds. Bucket i holds (base^i, base^(i+1)], base = 2^(2^-scale).
type histogram struct {
	scale      int
	count      uint64
	zero       uint64
	sum        float64
	min, max   float64
	pos, neg   map[int]uint64
	posR, negR [2]int // lowest and highest bucket in use
}

func newHistogram() *histogram {
	return &histogram{scale: startScale, min: math.Inf(1), max: math.Inf(-1), pos: map[int]uint64{}, neg: map[int]uint64{}}
}

func (h *histogram) add(v float64) {
	h.count++
	h.sum += v
	h.min, h.max = min(h.min, v), max(h.max, v)
	if v == 0 {
		h.zero++
		return
	}
	buckets, r := h.pos, &h.posR
	if v < 0 {
		buckets, r = h.neg, &h.negR
	}
	i := int(math.Ceil(math.Ldexp(math.Log2(math.Abs(v)), h.scale))) - 1
	if len(buckets) == 0 {
		*r = [2]int{i, i}
	}
	buckets[i]++
	r[0], r[1] = min(r[0], i), max(r[1], i)
	for h.posR[1]-h.posR[0] >= maxWidth || h.negR[1]-h.negR[0] >= maxWidth {
		h.halve()
	}
}

// halve joins neighbouring buckets.
func (h *histogram) halve() {
	h.scale--
	join := func(in map[int]uint64, r *[2]int) map[int]uint64 {
		out := make(map[int]uint64, len(in))
		for i, n := range in {
			out[i>>1] += n
		}
		r[0], r[1] = r[0]>>1, r[1]>>1
		return out
	}
	h.pos, h.neg = join(h.pos, &h.posR), join(h.neg, &h.negR)
}

type otlpHistogram struct {
	Count string       `json:"count"`
	Sum   float64      `json:"sum"`
	Min   float64      `json:"min"`
	Max   float64      `json:"max"`
	Scale int          `json:"scale"`
	Zero  string       `json:"zeroCount"`
	Pos   *otlpBuckets `json:"positive,omitempty"`
	Neg   *otlpBuckets `json:"negative,omitempty"`
}

type otlpBuckets struct {
	Offset int      `json:"offset"`
	Counts []string `json:"bucketCounts"`
}

func (h *histogram) otlp() *otlpHistogram {
	u := func(n uint64) string { return strconv.FormatUint(n, 10) }
	dense := func(in map[int]uint64, r [2]int) *otlpBuckets {
		if len(in) == 0 {
			return nil
		}
		b := &otlpBuckets{Offset: r[0], Counts: make([]string, r[1]-r[0]+1)}
		for i := range b.Counts {
			b.Counts[i] = u(in[r[0]+i])
		}
		return b
	}
	return &otlpHistogram{Count: u(h.count), Sum: h.sum, Min: h.min, Max: h.max, Scale: h.scale, Zero: u(h.zero),
		Pos: dense(h.pos, h.posR), Neg: dense(h.neg, h.negR)}
}
