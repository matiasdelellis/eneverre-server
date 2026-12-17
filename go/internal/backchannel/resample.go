package backchannel

// resampler converts mono signed 16-bit PCM between sample rates while
// preserving phase and partial output samples across calls. It is stateful
// and not safe for concurrent use.
type resampler struct {
	from, to int

	// Downsampling state: each output interval is the weighted average of the
	// input samples overlapping it. sum holds the already-accumulated part of
	// the current interval.
	phase int64
	sum   int64

	// Upsampling state: linear interpolation carries the previous input sample
	// and the next output position within [prev, current] in units of 1/to.
	havePrev bool
	prev     int16
	pos      int64
}

func newResampler(from, to int) *resampler {
	if from <= 0 || to <= 0 {
		return nil
	}
	return &resampler{from: from, to: to}
}

// process resamples one chunk. When the rates are equal it returns src as-is;
// callers must not modify the returned slice concurrently with src.
func (r *resampler) process(src []int16) []int16 {
	if r == nil || len(src) == 0 {
		return nil
	}
	if r.from == r.to {
		return src
	}
	if r.to < r.from {
		return r.down(src)
	}
	return r.up(src)
}

func (r *resampler) down(src []int16) []int16 {
	from, to := int64(r.from), int64(r.to)
	dst := make([]int16, 0, (int64(len(src))*to+r.phase)/from+1)
	for _, sample := range src {
		if r.phase+to < from {
			r.phase += to
			r.sum += int64(sample) * to
			continue
		}

		// Use the part of this sample that completes the output interval.
		width := from - r.phase
		r.sum += int64(sample) * width
		dst = append(dst, int16(r.sum/from))
		r.phase = to - width
		r.sum = int64(sample) * r.phase
	}
	return dst
}

func (r *resampler) up(src []int16) []int16 {
	from, to := int64(r.from), int64(r.to)
	dst := make([]int16, 0, (int64(len(src))*to)/from+2)

	i := 0
	if !r.havePrev {
		r.havePrev = true
		r.prev = src[0]
		r.pos = from
		dst = append(dst, src[0])
		i = 1
	}

	for ; i < len(src); i++ {
		s := src[i]
		for r.pos <= to {
			if r.pos == to {
				dst = append(dst, s)
			} else {
				v := (int64(r.prev)*(to-r.pos) + int64(s)*r.pos) / to
				dst = append(dst, int16(v))
			}
			r.pos += from
		}
		r.pos -= to
		r.prev = s
	}
	return dst
}
