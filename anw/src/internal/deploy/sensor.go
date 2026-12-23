// Package deploy connects ANW agents to real machines: it reads host
// metrics and service probes, tracks assets, predicts when a limit will
// be hit, and carries out repairs the network has agreed on.
package deploy

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Normalizer turns a raw metric into the scale agents reason on, where
// 10 is ordinary and the relative distance from 10 is how unusual a
// reading is. It learns what is ordinary from its first readings, so
// milliseconds and percentages need no hand-set thresholds.
type Normalizer struct {
	// Need is how many readings to calibrate on. Floor is the smallest
	// spread treated as meaningful, as a fraction of the typical value,
	// so a very steady metric does not alarm over nothing.
	Need  int
	Floor float64

	first       []float64
	mid, spread float64
}

const (
	ordinary = 10.0

	// hostUnusual is the reading from which a host metric is reported.
	hostUnusual = 1.5 * ordinary
	failed      = 50.0 // reading reported when the source cannot be read
)

func middle(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

// Scale converts one raw reading.
func (n *Normalizer) Scale(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return failed
	}
	if len(n.first) < n.Need {
		n.first = append(n.first, x)
		if len(n.first) == n.Need {
			n.mid = middle(n.first)
			dev := make([]float64, len(n.first))
			for i, v := range n.first {
				dev[i] = math.Abs(v - n.mid)
			}
			n.spread = math.Max(1.4826*middle(dev), math.Max(n.Floor*math.Abs(n.mid), 1e-9))
		}
		return ordinary
	}
	z := math.Abs(x-n.mid) / n.spread
	if z <= 3 {
		return ordinary
	}
	return ordinary * (1 + math.Min((z-3)/3, 4))
}

// Ready reports whether calibration is finished.
func (n *Normalizer) Ready() bool { return len(n.first) >= n.Need }

// HostSensor reads one metric of the machine it runs on: "cpu", "mem" or
// "disk:<path>". It implements agent.Sensor.
type HostSensor struct {
	Metric string
	Norm   Normalizer

	mu                  sync.Mutex
	lastIdle, lastTotal uint64
	raw                 float64
	err                 error
	odd                 bool // used by the agent's loop only
}

// last returns the most recent sample without taking a new one.
func (h *HostSensor) last() (float64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.raw, h.err
}

// Sample reads the raw metric, as a percentage in use.
func (h *HostSensor) Sample() (float64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.Metric == "cpu":
		idle, total, err := cpuTimes()
		if err != nil {
			h.err = err
			return 0, err
		}
		if total > h.lastTotal && h.lastTotal > 0 {
			// Over very short spans Windows can report idle time running
			// backwards or ahead of the total, so work signed and clamp.
			d := float64(int64(idle - h.lastIdle))
			h.raw = math.Max(0, math.Min(100, 100*(1-d/float64(total-h.lastTotal))))
		}
		h.lastIdle, h.lastTotal, h.err = idle, total, nil
	case h.Metric == "mem":
		h.raw, h.err = memUsed()
	case strings.HasPrefix(h.Metric, "disk:"):
		h.raw, h.err = diskUsed(strings.TrimPrefix(h.Metric, "disk:"))
	default:
		h.err = fmt.Errorf("unknown metric %q", h.Metric)
	}
	return h.raw, h.err
}

func (h *HostSensor) Read() float64 {
	v, err := h.Sample()
	if err != nil {
		return failed
	}
	return h.Norm.Scale(v)
}

// Probe checks a service. Target is an http(s) URL or tcp://host:port.
func Probe(ctx context.Context, target string) (time.Duration, error) {
	t0 := time.Now()
	if addr, ok := strings.CutPrefix(target, "tcp://"); ok {
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return 0, err
		}
		c.Close()
		return time.Since(t0), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		return 0, fmt.Errorf("%s", resp.Status)
	}
	return time.Since(t0), nil
}

// probeClient opens a fresh connection each time: a kept-alive one can
// outlive the service's ability to accept new clients.
var probeClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// Watch probes a target in the background, so a hung service never
// blocks the agent's loop. It implements agent.Sensor.
type Watch struct {
	Target string
	Norm   Normalizer

	mu      sync.Mutex
	latency time.Duration
	err     error
	fails   int // consecutive
	oks     int
	probes  int
}

// Run probes every interval until ctx ends.
func (w *Watch) Run(ctx context.Context, every, timeout time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		pc, cancel := context.WithTimeout(ctx, timeout)
		d, err := Probe(pc, w.Target)
		cancel()
		if ctx.Err() != nil {
			return
		}
		w.mu.Lock()
		w.latency, w.err = d, err
		w.probes++
		if err != nil {
			w.fails, w.oks = w.fails+1, 0
		} else {
			w.fails, w.oks = 0, w.oks+1
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// State returns the latest outcome.
func (w *Watch) State() (latency time.Duration, fails, probes int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.latency, w.fails, w.probes, w.err
}

func (w *Watch) Read() float64 {
	lat, fails, probes, _ := w.State()
	switch {
	case probes == 0:
		return ordinary
	case fails > 0:
		return failed
	}
	return w.Norm.Scale(float64(lat) / float64(time.Millisecond))
}
