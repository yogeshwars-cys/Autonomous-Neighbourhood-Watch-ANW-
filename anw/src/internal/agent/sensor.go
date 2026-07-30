package agent

import (
	"math/rand"
	"time"
)

// SyntheticSensor produces noisy-but-stable readings around a mean, with
// occasional injected spikes. It exists purely so a single agent has
// something to react to before there's any real environment, network, or
// other agents to observe. It implements Sensor.
type SyntheticSensor struct {
	Mean      float64
	StdDev    float64
	SpikeProb float64 // chance per reading that a spike is injected
	SpikeMag  float64
	rng       *rand.Rand
}

func NewSyntheticSensor(mean, stddev, spikeProb, spikeMag float64) *SyntheticSensor {
	return NewSeededSyntheticSensor(mean, stddev, spikeProb, spikeMag, time.Now().UnixNano())
}

// NewSeededSyntheticSensor is NewSyntheticSensor with the RNG seed
// supplied rather than taken from the clock.
//
// It exists because Milestone 10's central claim — "reflection changes
// no behaviour" — is asserted end-to-end by running the same network
// twice, and an unseeded sensor made that comparison strictly weaker
// than it looked. The demo could only claim ORDER-OF-MAGNITUDE
// agreement between its two arms, because the two arms were watching
// two different random worlds. With a seed threaded through, arm N of
// the reflect run and arm N of the control run observe the identical
// sequence, and any divergence is attributable rather than shrugged at.
//
// Deliberately a second constructor rather than a changed signature:
// every existing caller keeps clock-seeded behaviour, so no test or
// milestone before this one changes.
func NewSeededSyntheticSensor(mean, stddev, spikeProb, spikeMag float64, seed int64) *SyntheticSensor {
	return &SyntheticSensor{
		Mean:      mean,
		StdDev:    stddev,
		SpikeProb: spikeProb,
		SpikeMag:  spikeMag,
		rng:       rand.New(rand.NewSource(seed)),
	}
}

func (s *SyntheticSensor) Read() float64 {
	v := s.Mean + s.rng.NormFloat64()*s.StdDev
	if s.rng.Float64() < s.SpikeProb {
		v += s.SpikeMag
	}
	return v
}
