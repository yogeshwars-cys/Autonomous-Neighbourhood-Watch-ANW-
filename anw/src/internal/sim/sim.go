// Package sim runs whole ANW networks in virtual time. Agents are the
// production agents; only the clock and the transport are simulated, so
// a run is deterministic for a given seed and much faster than real time.
package sim

import (
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"time"

	"anw/internal/agent"
)

// Config describes a simulated network.
type Config struct {
	Nodes     int
	Tick      time.Duration // sense interval
	Heartbeat time.Duration
	Reflect   time.Duration // reflection cadence; 0 means 30s
	Latency   time.Duration // mean one-way delay (uniform 0.5x to 1.5x)
	Loss      float64       // independent drop probability per packet
	Seed      int64
}

type event struct {
	at  time.Time
	seq int
	do  func()
}
type queue []event

func (q queue) Len() int { return len(q) }
func (q queue) Less(i, j int) bool {
	if !q[i].at.Equal(q[j].at) {
		return q[i].at.Before(q[j].at)
	}
	return q[i].seq < q[j].seq
}
func (q queue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *queue) Push(x any)   { *q = append(*q, x.(event)) }
func (q *queue) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

// Net is a simulated network of agents.
type Net struct {
	Cfg    Config
	Agents []*agent.Agent
	Down   []bool // crashed nodes neither run nor receive

	// Filter may drop or rewrite a packet (return false to drop). It
	// runs per destination and is how faults and attacks are injected.
	Filter func(from, to int, hb *agent.Heartbeat) bool

	Packets int
	Bytes   int64
	MaxSize int

	// lastWire caches the decoded form of the latest broadcast, since one
	// heartbeat goes to every peer. Receivers treat its maps and slices
	// as read-only.
	lastFrom int
	lastTS   time.Time
	lastWire agent.Heartbeat
	lastSize int

	start, now time.Time
	seq        int
	q          queue
	rng        *rand.Rand
}

// ID and Addr name simulated nodes.
func ID(i int) string   { return fmt.Sprintf("node-%02d", i) }
func Addr(i int) string { return fmt.Sprintf("sim:%d", i) }

type link struct {
	n    *Net
	from int
}

func (l *link) Listen(context.Context) <-chan agent.Heartbeat { return nil }
func (l *link) Send(addr string, hb agent.Heartbeat) error {
	var to int
	if _, err := fmt.Sscanf(addr, "sim:%d", &to); err != nil || to < 0 || to >= len(l.n.Agents) {
		return fmt.Errorf("no such node %q", addr)
	}
	l.n.send(l.from, to, hb)
	return nil
}

// New builds the network. build configures agent i after networking is
// attached; sensor supplies its readings.
func New(cfg Config, sensor func(i int) agent.Sensor, build func(i int, a *agent.Agent)) *Net {
	if cfg.Reflect == 0 {
		cfg.Reflect = 30 * time.Second
	}
	start := time.Unix(1_700_000_000, 0)
	n := &Net{Cfg: cfg, start: start, now: start, rng: rand.New(rand.NewSource(cfg.Seed)), Down: make([]bool, cfg.Nodes)}
	agent.SetClock(func() time.Time { return n.now })
	for i := 0; i < cfg.Nodes; i++ {
		var seeds []string
		if i > 0 {
			seeds = []string{Addr(0)}
		}
		a := agent.New(ID(i), sensor(i), cfg.Tick).WithNetwork(&link{n, i}, seeds, cfg.Heartbeat)
		if build != nil {
			build(i, a)
		}
		n.Agents = append(n.Agents, a)
	}
	for i := range n.Agents {
		i, a := i, n.Agents[i]
		phase := func(p time.Duration) time.Duration { return time.Duration(n.rng.Int63n(int64(p))) }
		n.every(i, cfg.Tick, phase(cfg.Tick), func() { a.StepSense(n.now) })
		n.every(i, cfg.Heartbeat, phase(cfg.Heartbeat), a.StepHeartbeat)
		n.every(i, a.StaleThreshold/2, phase(a.StaleThreshold/2), a.StepLiveness)
		n.every(i, cfg.Reflect, cfg.Reflect, func() { a.StepReflect(n.now) })
	}
	return n
}

func (n *Net) at(t time.Time, do func()) {
	n.seq++
	heap.Push(&n.q, event{t, n.seq, do})
}

// At schedules do at an offset from the start of the run.
func (n *Net) At(d time.Duration, do func()) { n.at(n.start.Add(d), do) }

func (n *Net) every(i int, p, first time.Duration, do func()) {
	var fire func()
	next := n.start.Add(first)
	fire = func() {
		if !n.Down[i] {
			do()
		}
		next = next.Add(p)
		n.at(next, fire)
	}
	n.at(next, fire)
}

func (n *Net) send(from, to int, hb agent.Heartbeat) {
	// Round-trip the wire format so simulated agents can only ever see
	// what a real packet would carry.
	if n.lastSize == 0 || n.lastFrom != from || !n.lastTS.Equal(hb.Timestamp) {
		raw, err := json.Marshal(hb)
		if err != nil {
			return
		}
		n.lastWire = agent.Heartbeat{}
		if json.Unmarshal(raw, &n.lastWire) != nil {
			return
		}
		n.lastFrom, n.lastTS, n.lastSize = from, hb.Timestamp, len(raw)
	}
	got := n.lastWire
	n.Packets++
	n.Bytes += int64(n.lastSize)
	if n.lastSize > n.MaxSize {
		n.MaxSize = n.lastSize
	}
	if n.Filter != nil && !n.Filter(from, to, &got) {
		return
	}
	if n.Cfg.Loss > 0 && n.rng.Float64() < n.Cfg.Loss {
		return
	}
	got.SourceAddr = Addr(from)
	delay := time.Duration((0.5 + n.rng.Float64()) * float64(n.Cfg.Latency))
	n.at(n.now.Add(delay), func() {
		if !n.Down[to] {
			got.ReceivedAt = n.now
			n.Agents[to].Deliver(got)
		}
	})
}

// Run advances virtual time to the given offset from the start.
func (n *Net) Run(until time.Duration) {
	end := n.start.Add(until)
	for len(n.q) > 0 && !n.q[0].at.After(end) {
		e := heap.Pop(&n.q).(event)
		n.now = e.at
		e.do()
	}
	n.now = end
}

// Now is the current virtual time; Elapsed is its offset from the start.
func (n *Net) Now() time.Time         { return n.now }
func (n *Net) Elapsed() time.Duration { return n.now.Sub(n.start) }

// Close restores the wall clock.
func (n *Net) Close() { agent.SetClock(nil) }

// Inject delivers a packet crafted by an outsider to every live node, as
// if it came from the given address.
func (n *Net) Inject(addr string, hb agent.Heartbeat) {
	for i := range n.Agents {
		i := i
		got := hb
		got.SourceAddr = addr
		n.at(n.now.Add(n.Cfg.Latency), func() {
			if !n.Down[i] {
				got.ReceivedAt = n.now
				n.Agents[i].Deliver(got)
			}
		})
	}
}

// Every schedules do on a fixed period from a given offset.
func (n *Net) Every(from, period time.Duration, do func()) {
	var fire func()
	at := from
	fire = func() {
		do()
		at += period
		n.At(at, fire)
	}
	n.At(from, fire)
}
