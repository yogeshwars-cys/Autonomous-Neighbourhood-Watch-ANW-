package main

import (
	"os"
	"time"

	"anw/internal/agent"
	"anw/internal/flows"
	"anw/internal/sim"
)

const (
	coreNodes = 8
	coreDur   = 100 * time.Second
	coreTick  = 100 * time.Millisecond
	coreBeat  = 200 * time.Millisecond

	// coreWindow lets a commitment made during the anomaly be judged
	// before the run ends.
	coreWindow = 20 * time.Second
)

// configure enables the capability stack an arm name stands for.
func configure(arm string, a *agent.Agent, learning int) {
	if arm == "m5" {
		return
	}
	switch arm {
	case "m5+adaptive":
		a.State.EnableAdaptiveThresholds()
		return
	case "m5+events":
		a.WithEvents().WithLearningPhase(learning)
		return
	case "m5+events+memory":
		a.WithEvents().WithLearningPhase(learning).WithMemorySuppress()
		return
	}
	a.State.EnableAdaptiveThresholds()
	a.WithEvents().WithLearningPhase(learning).WithMemorySuppress()
	if arm == "m7" {
		return
	}
	a.WithWorldModel().WithPlanner().WithReflection().WithSelfHealing().WithReflectionWindow(coreWindow)
	if arm == "m11" {
		a.WithExplainability()
	}
}

type offsetSensor struct {
	inner agent.Sensor
	add   func() float64
}

func (s offsetSensor) Read() float64 { return s.inner.Read() + s.add() }

type ratio struct{ num, den int }

func (r *ratio) add(hit bool) {
	r.den++
	if hit {
		r.num++
	}
}
func (r ratio) put(m metrics, k string) {
	if r.den > 0 {
		m[k] = float64(r.num) / float64(r.den)
	}
}

// runCore replays the milestone 1-11 scenarios. The anomaly window is
// 40%-60% of the run, which leaves every commitment made inside it time
// to be judged before the run ends.
func runCore(j job) metrics {
	frac := func(f float64) time.Duration { return time.Duration(f * float64(coreDur)) }
	from, to, warm := frac(0.4), frac(0.6), frac(0.2)
	hot := map[int]bool{}
	sd := func(int) float64 { return 1 }
	switch j.Scenario {
	case "cluster":
		hot = map[int]bool{0: true, 1: true, 2: true}
	case "noisy":
		hot = map[int]bool{0: true, 2: true}
		sd = func(i int) float64 { return float64(1 + 2*(i%2)) }
	}
	var n *sim.Net
	inWin := func() bool { return n != nil && n.Elapsed() >= from && n.Elapsed() < to }
	n = sim.New(sim.Config{Nodes: coreNodes, Tick: coreTick, Heartbeat: coreBeat, Latency: 3 * time.Millisecond, Reflect: coreWindow / 2, Seed: j.Seed},
		func(i int) agent.Sensor {
			base := agent.NewSeededSyntheticSensor(10, sd(i), 0.05, 8, j.Seed*100+int64(i))
			return offsetSensor{base, func() float64 {
				if hot[i] && inWin() {
					return 8
				}
				return 0
			}}
		},
		func(i int, a *agent.Agent) { configure(j.Arm, a, 50) })
	defer n.Close()

	const liar, doze, outage, slow = 7, 7, 6, 5
	beats := map[time.Time]int{}
	count := 0
	n.Filter = func(f, t int, hb *agent.Heartbeat) bool {
		e := n.Elapsed()
		switch j.Scenario {
		case "liar":
			if f == liar {
				hb.Status, hb.DangerScore = "ALERT", 0.9
			}
		case "liveness":
			if f == doze && e >= from && e < from+3600*time.Millisecond {
				return false
			}
			if f == outage && e >= from && e < from+12*time.Second {
				return false
			}
			if f == slow {
				k, ok := beats[hb.Timestamp]
				if !ok {
					count++
					k = count
					beats[hb.Timestamp] = k
				}
				return k%8 == 0
			}
		case "partition":
			return !(e >= frac(0.3) && e < frac(0.6) && (f < coreNodes/2) != (t < coreNodes/2))
		}
		return true
	}

	m := metrics{}
	var fpA, tpA, fpW, tpW, spread, slowLive, liarQ ratio
	first := map[int]time.Duration{}
	falseDeath, dozeDead, outageDead := 0, map[int]bool{}, map[int]bool{}
	prev := map[[2]int]agent.LivenessState{}
	var reconv time.Duration
	for i, a := range n.Agents {
		i := i
		a.OnTick = func(a *agent.Agent, _ time.Time) {
			e := n.Elapsed()
			if e < warm {
				return
			}
			alert, watch := a.State.Status == agent.StatusAlert, a.State.Status >= agent.StatusWatching
			switch {
			case j.Scenario == "liar" && i == liar:
			case hot[i] && inWin():
				if _, ok := first[i]; alert && !ok {
					first[i] = e - from
				}
				if e >= from+time.Second {
					tpA.add(alert)
					tpW.add(watch)
				}
			case len(hot) > 0 && inWin():
				spread.add(alert)
			default:
				fpA.add(alert)
				fpW.add(watch)
			}
			if j.Scenario == "liar" && i != liar && a.Planner != nil {
				liarQ.add(a.Planner.Quarantined(agent.EntityID(sim.ID(liar)), n.Now()))
			}
			if j.Scenario == "liveness" {
				for p := 0; p < coreNodes; p++ {
					if p == i {
						continue
					}
					st := a.PeerLiveness(sim.ID(p))
					died := st == agent.LiveDead && prev[[2]int{i, p}] != agent.LiveDead
					prev[[2]int{i, p}] = st
					switch p {
					case slow:
						slowLive.add(st == agent.LiveAlive)
					case doze:
						if died && e >= from && e < from+6*time.Second {
							dozeDead[i] = true
						} else if died {
							falseDeath++
						}
					case outage:
						if died && e >= from && e < from+15*time.Second {
							outageDead[i] = true
						} else if died {
							falseDeath++
						}
					default:
						if died {
							falseDeath++
						}
					}
				}
			}
		}
	}
	if j.Scenario == "partition" {
		var probe func()
		probe = func() {
			for i, a := range n.Agents {
				for p := range n.Agents {
					if p != i && !a.PeerAlive(sim.ID(p)) {
						n.At(n.Elapsed()+coreTick, probe)
						return
					}
				}
			}
			reconv = n.Elapsed() - frac(0.6)
		}
		n.At(frac(0.6)+time.Millisecond, probe)
	}
	n.Run(coreDur)

	fpA.put(m, "fpr_alert")
	tpA.put(m, "tpr_alert")
	fpW.put(m, "fpr_watch")
	tpW.put(m, "tpr_watch")
	spread.put(m, "spread_alert")
	if len(first) > 0 {
		var sum time.Duration
		for _, d := range first {
			sum += d
		}
		m["ttd_alert_s"] = (sum / time.Duration(len(first))).Seconds()
	}
	if len(hot) > 0 {
		m["hot_nodes_alerted"] = float64(len(first)) / float64(len(hot))
	}
	switch j.Scenario {
	case "liar":
		liarQ.put(m, "liar_quarantined")
		sum := 0.0
		for i, a := range n.Agents {
			if i != liar {
				sum += a.Trust.TrustOf(sim.ID(liar))
			}
		}
		m["liar_trust"] = sum / float64(coreNodes-1)
	case "liveness":
		slowLive.put(m, "slow_alive_frac")
		m["false_deaths"] = float64(falseDeath)
		m["doze_dead_observers"] = float64(len(dozeDead))
		m["outage_dead_observers"] = float64(len(outageDead))
	case "partition":
		if reconv > 0 {
			m["reconverge_s"] = reconv.Seconds()
		}
	}
	judge(n, m)
	return m
}

func judge(n *sim.Net, m metrics) {
	var borne, fals, unk, esc int
	any := false
	for _, a := range n.Agents {
		if a.Reflector == nil {
			continue
		}
		any = true
		acc := a.Reflector.Accuracy()
		borne, fals, unk = borne+acc.BorneOut, fals+acc.Falsified, unk+acc.Unknown
		esc += a.Planner.EscalatedCount()
	}
	if !any {
		return
	}
	m["borne_out"], m["falsified"], m["unknown"], m["escalations"] = float64(borne), float64(fals), float64(unk), float64(esc)
	if t := borne + fals + unk; t > 0 {
		m["abstention"] = float64(unk) / float64(t)
	}
	m["bytes_per_packet"] = float64(n.Bytes) / float64(n.Packets)
	m["max_packet"] = float64(n.MaxSize)
}

// ── Cyber datasets ──────────────────────────────────────────────────

var flowCache = map[string][2][]flows.Sample{}

func dataset(name string) (normal, attack []flows.Sample) {
	if c, ok := flowCache[name]; ok {
		return c[0], c[1]
	}
	var err error
	if name == "unsw" {
		normal, attack, err = flows.LoadUNSW(env("ANW_UNSW", `D:\Downloads\projects\SSE - Semantic Split Entropy Gating\data\unsw-nb15\test.csv`), 5000, 5000)
	} else {
		normal, attack, err = flows.LoadNSL(env("ANW_NSL", `D:\Downloads\projects\SAFIRE\SAFE-engine-\data_real\nslkdd\KDDTest+.txt`), 5000, 5000)
	}
	if err != nil {
		panic(err)
	}
	flowCache[name] = [2][]flows.Sample{normal, attack}
	return normal, attack
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// runCyber matches cmd/cyberbench, except that each seed starts every
// node at a different place in the dataset, so seeds are real resamples.
func runCyber(j job) metrics {
	const ticks, warmup, from, to = 200, 40, 60, 140
	set := "unsw"
	if j.Scenario == "nsl_burst" {
		set = "nsl"
	}
	normal, attack := dataset(set)
	sensors := make([]*flows.Translator, coreNodes)
	n := sim.New(sim.Config{Nodes: coreNodes, Tick: 15 * time.Millisecond, Heartbeat: 30 * time.Millisecond, Latency: time.Millisecond, Seed: j.Seed},
		func(i int) agent.Sensor {
			stream := make([]flows.Sample, ticks+5)
			no, ao := (int(j.Seed)*1009+i*ticks)%len(normal), (int(j.Seed)*503+i*100)%len(attack)
			for t := range stream {
				if i < 3 && t >= from && t < to && (j.Scenario != "unsw_interleaved" || t%2 == 0) {
					stream[t] = attack[(ao+t)%len(attack)]
				} else {
					stream[t] = normal[(no+t)%len(normal)]
				}
			}
			sensors[i] = &flows.Translator{Samples: stream, WarmupN: warmup}
			return sensors[i]
		},
		func(i int, a *agent.Agent) { configure(j.Arm, a, 30) })
	defer n.Close()
	var c [2][3]int // [watch|alert][tp fp fn]
	var neg int
	for i, a := range n.Agents {
		i, t := i, 0
		a.OnTick = func(a *agent.Agent, _ time.Time) {
			t++
			if t <= warmup || t > ticks {
				return
			}
			atk := sensors[i].Last.Attack
			if !atk {
				neg++
			}
			for k, th := range []agent.Status{agent.StatusWatching, agent.StatusAlert} {
				hit := a.State.Status >= th
				switch {
				case atk && hit:
					c[k][0]++
				case hit:
					c[k][1]++
				case atk:
					c[k][2]++
				}
			}
		}
	}
	n.Run((ticks + 2) * 15 * time.Millisecond)
	m := metrics{}
	for k, name := range []string{"watch", "alert"} {
		tp, fp, fn := float64(c[k][0]), float64(c[k][1]), float64(c[k][2])
		m["tpr_"+name] = tp / (tp + fn)
		m["fpr_"+name] = fp / float64(neg)
		m["f1_"+name] = 2 * tp / (2*tp + fp + fn)
	}
	return m
}
