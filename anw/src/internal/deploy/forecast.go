package deploy

import (
	"math"
	"sort"
	"time"
)

// Forecast predicts when a slowly growing metric will reach a limit. It
// uses the Theil-Sen slope (the median of all pairwise slopes), which a
// few outliers cannot move, and only speaks when a Mann-Kendall test says
// the trend is unlikely to be chance.
type Forecast struct {
	Limit float64
	Keep  int // readings remembered (default 120)

	t []time.Time
	v []float64
}

// trendZ is the Mann-Kendall score a trend must exceed: about a 1 in 1000
// chance of a false trend on a flat, noisy metric per independent look.
const (
	trendZ    = 3.3
	minPoints = 12
)

// Add records a reading.
func (f *Forecast) Add(at time.Time, v float64) {
	keep := f.Keep
	if keep == 0 {
		keep = 120
	}
	f.t, f.v = append(f.t, at), append(f.v, v)
	if len(f.v) > keep {
		f.t, f.v = f.t[1:], f.v[1:]
	}
}

// Reset forgets the past, for use after the asset has been serviced.
func (f *Forecast) Reset() { f.t, f.v = nil, nil }

// Until returns how long until the limit is reached at the current trend.
// ok is false when there is no upward trend worth acting on.
func (f *Forecast) Until() (left time.Duration, ok bool) {
	n := len(f.v)
	if n < minPoints {
		return 0, false
	}
	s := 0
	slopes := make([]float64, 0, n*(n-1)/2)
	ties := map[float64]int{}
	for i := 0; i < n; i++ {
		ties[f.v[i]]++
		for j := i + 1; j < n; j++ {
			switch d := f.v[j] - f.v[i]; {
			case d > 0:
				s++
			case d < 0:
				s--
			}
			if dt := f.t[j].Sub(f.t[i]).Seconds(); dt > 0 {
				slopes = append(slopes, (f.v[j]-f.v[i])/dt)
			}
		}
	}
	nn := float64(n)
	variance := nn * (nn - 1) * (2*nn + 5)
	for _, k := range ties {
		q := float64(k)
		variance -= q * (q - 1) * (2*q + 5)
	}
	variance /= 18
	if variance <= 0 || len(slopes) == 0 || (float64(s)-1)/math.Sqrt(variance) < trendZ {
		return 0, false
	}
	sort.Float64s(slopes)
	slope := slopes[len(slopes)/2]
	if slope <= 0 {
		return 0, false
	}
	now := middle(f.v[n-5:])
	if now >= f.Limit {
		return 0, true
	}
	sec := (f.Limit - now) / slope
	if sec > 365*24*3600 {
		return 0, false
	}
	return time.Duration(sec * float64(time.Second)), true
}
