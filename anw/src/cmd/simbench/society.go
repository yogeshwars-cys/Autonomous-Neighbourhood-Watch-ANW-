package main

import (
	"crypto/ed25519"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"

	"anw/internal/agent"
	"anw/internal/flows"
	"anw/internal/sim"
)

func netCfg(n int, seed int64) sim.Config {
	return sim.Config{Nodes: n, Tick: 100 * time.Millisecond, Heartbeat: 200 * time.Millisecond, Latency: 5 * time.Millisecond, Seed: seed}
}

func calmSensors(seed int64) func(int) agent.Sensor {
	return func(i int) agent.Sensor { return agent.NewSeededSyntheticSensor(10, 1, 0.02, 8, seed*100+int64(i)) }
}

func jain(v []float64) float64 {
	var s, q float64
	for _, x := range v {
		s, q = s+x, q+x*x
	}
	if q == 0 {
		return 1
	}
	return s * s / (float64(len(v)) * q)
}

// runTasks: 60 tasks of mixed size arrive at 3 of 10 agents with unequal
// speeds. "self" keeps work where it arrived, "random" hands each task to
// a random agent and hopes, "board" is Milestone 12.
func runTasks(j job) metrics {
	const nodes, tasks, horizon = 10, 60, 150 * time.Second
	r := rand.New(rand.NewSource(j.Seed))
	n := sim.New(netCfg(nodes, j.Seed), calmSensors(j.Seed), func(i int, a *agent.Agent) {
		a.WithSelfHealing().WithTasks(0, 0.5+float64(i%3)*0.5, nil)
	})
	defer n.Close()
	n.Filter = func(f, t int, hb *agent.Heartbeat) bool {
		if j.Arm != "board" {
			hb.Tasks, hb.Load = nil, nil
		}
		e := n.Elapsed()
		return !(j.Scenario == "partition" && e > 12*time.Second && e < 40*time.Second && (f < 5) != (t < 5))
	}
	born, done := map[string]time.Duration{}, map[string]time.Duration{}
	for k := 0; k < tasks; k++ {
		t := agent.Task{ID: fmt.Sprintf("t%02d", k), Work: 1 + 3*r.Float64()}
		to := r.Intn(3)
		if j.Arm == "random" {
			to = r.Intn(nodes)
		}
		at := 5*time.Second + time.Duration(r.Intn(10000))*time.Millisecond
		born[t.ID] = at
		n.At(at, func() { n.Agents[to].Board.Submit(t, n.Now()) })
	}
	if j.Scenario == "crash" {
		n.At(18*time.Second, func() { n.Down[0], n.Down[4], n.Down[7] = true, true, true })
	}
	n.Every(5*time.Second, 100*time.Millisecond, func() {
		for i, a := range n.Agents {
			if n.Down[i] {
				continue
			}
			for _, rec := range a.Board.Records() {
				if _, ok := done[rec.ID]; !ok && rec.State == agent.TaskDone {
					done[rec.ID] = n.Elapsed()
				}
			}
		}
	})
	n.Run(horizon)
	m := metrics{"done_frac": float64(len(done)) / tasks}
	var lat []float64
	last := time.Duration(0)
	for id, at := range done {
		lat = append(lat, (at - born[id]).Seconds())
		if at > last {
			last = at
		}
	}
	sort.Float64s(lat)
	m["latency_median_s"], m["latency_p95_s"] = lat[len(lat)/2], lat[len(lat)*95/100]
	if len(done) == tasks {
		m["makespan_s"] = last.Seconds() - 5
	}
	executed := 0
	var share []float64
	for _, a := range n.Agents {
		executed += a.Board.Executed
		share = append(share, float64(a.Board.Executed)/a.Board.Rate)
	}
	m["duplicate_frac"] = float64(executed-len(done)) / tasks
	if j.Scenario == "steady" {
		m["fairness_jain"] = jain(share)
	}
	return m
}

// runDuty: how much of the network gets looked into when every peer is
// uncertain, as the network grows.
func runDuty(j job) metrics {
	nodes, _ := strconv.Atoi(strings.TrimLeft(j.Scenario[1:], "0"))
	n := sim.New(sim.Config{Nodes: nodes, Tick: 200 * time.Millisecond, Heartbeat: time.Second, Latency: 5 * time.Millisecond, Seed: j.Seed},
		calmSensors(j.Seed), func(i int, a *agent.Agent) {
			configure("m11", a, 50)
			if j.Arm == "roster" {
				a.WithTasks(0, 1, nil)
			}
		})
	defer n.Close()
	asked := map[string]int{}
	n.Filter = func(f, t int, hb *agent.Heartbeat) bool {
		if n.Elapsed() > 10*time.Second && t == (f+1)%nodes {
			for _, id := range hb.CorroborationRequests {
				asked[string(id)]++
			}
		}
		return true
	}
	var exhausted ratio
	for _, a := range n.Agents {
		a.OnTick = func(a *agent.Agent, _ time.Time) {
			if n.Elapsed() < 10*time.Second {
				return
			}
			for _, p := range a.Planner.Plans() {
				exhausted.add(strings.HasPrefix(p.Explanation, "BUDGET EXHAUSTED"))
			}
		}
	}
	n.Run(40 * time.Second)
	total := 0
	for _, k := range asked {
		total += k
	}
	m := metrics{"peers_examined_frac": float64(len(asked)) / float64(nodes)}
	exhausted.put(m, "budget_exhausted_frac")
	if len(asked) > 0 {
		m["requests_per_peer"] = float64(total) / float64(len(asked))
	}
	return m
}

// runPlans: three agents respond to one incident at the same moment with
// different ideas, two of them mutually exclusive. "solo" has each act on
// its own plan; "council" is Milestone 13.
func runPlans(j job) metrics {
	c := netCfg(7, j.Seed)
	if s, ok := strings.CutPrefix(j.Scenario, "loss"); ok {
		v, _ := strconv.Atoi(s)
		c.Loss = float64(v) / 100
	}
	r := rand.New(rand.NewSource(j.Seed))
	n := sim.New(c, calmSensors(j.Seed), func(i int, a *agent.Agent) {
		a.WithSelfHealing().WithTasks(0, 1, nil).WithCouncil(7)
	})
	defer n.Close()
	n.Filter = func(f, t int, _ *agent.Heartbeat) bool {
		e := n.Elapsed()
		return !(j.Scenario == "partition" && e > 4*time.Second && e < 25*time.Second && (f < 3) != (t < 3))
	}
	ideas := [][]agent.PlanStep{
		{{Kind: "drain", Target: "db", Work: 1}, {Kind: "restart", Target: "db", Work: 2, After: []string{"drain:db"}, Choice: "fix"}},
		{{Kind: "failover", Target: "db", Work: 1, After: []string{"drain:db"}, Choice: "fix"}},
		{{Kind: "drain", Target: "db", Work: 1}, {Kind: "notify", Target: "db", Work: 0.5}},
	}
	start := 5 * time.Second
	for k, who := range r.Perm(7)[:3] {
		k, who := k, who
		n.At(start+time.Duration(r.Intn(400))*time.Millisecond, func() {
			a := n.Agents[who]
			if j.Arm == "council" {
				a.Council.Propose("db-down", ideas[k], n.Now())
				return
			}
			for _, s := range ideas[k] {
				a.Board.Submit(agent.Task{ID: fmt.Sprintf("%d/%s", who, s.ID()), Kind: s.Kind, Subject: s.Target, Work: s.Work}, n.Now())
			}
		})
	}
	var all, finished time.Duration
	n.Every(start, 100*time.Millisecond, func() {
		if j.Arm != "council" {
			return
		}
		agreed, fin := 0, 0
		for _, a := range n.Agents {
			if _, _, ok := a.Council.Committed("db-down"); ok {
				agreed++
			}
			if a.Finished("db-down") {
				fin++
			}
		}
		if all == 0 && agreed == 7 {
			all = n.Elapsed() - start
		}
		if finished == 0 && fin == 7 {
			finished = n.Elapsed() - start
		}
	})
	n.Run(60 * time.Second)
	ran, kinds := 0, map[string]int{}
	seen := map[string]bool{}
	for _, a := range n.Agents {
		for _, rec := range a.Board.Records() {
			if rec.State == agent.TaskDone && !seen[rec.ID] {
				seen[rec.ID] = true
				ran++
				kinds[rec.Kind]++
			}
		}
	}
	m := metrics{"steps_run": float64(ran), "contradictory": 0, "repeated_steps": float64(ran - len(kinds))}
	if kinds["restart"] > 0 && kinds["failover"] > 0 {
		m["contradictory"] = 1
	}
	if all > 0 {
		m["all_agreed_s"] = all.Seconds()
	}
	if finished > 0 {
		m["all_finished_s"] = finished.Seconds()
	}
	return m
}

// runLessons: nodes 0-2 are attacked first, nodes 3-5 later with
// different samples of the same dataset. The score is the second wave:
// does the first group's experience help the second?
func runLessons(j job) metrics {
	const nodes, ticks, warm = 8, 420, 40
	wave := func(i, t int) bool {
		// three separate bursts per wave, so there are outcomes to learn from
		in := func(from int) bool { return t >= from && t < from+130 && (t-from)%45 < 30 }
		return (i < 3 && in(60)) || (i >= 3 && i < 6 && in(260))
	}
	sensors := make([]agent.Sensor, nodes)
	attacked := make([]func() bool, nodes)
	n := sim.New(sim.Config{Nodes: nodes, Tick: 100 * time.Millisecond, Heartbeat: 200 * time.Millisecond, Latency: 5 * time.Millisecond, Seed: j.Seed},
		func(i int) agent.Sensor {
			if j.Scenario == "synthetic" {
				t, r := -1, rand.New(rand.NewSource(j.Seed*100+int64(i)))
				attacked[i] = func() bool { return wave(i, t) }
				sensors[i] = sensorFunc(func() float64 {
					t++
					v := 10 + r.NormFloat64()
					if r.Float64() < 0.03 {
						v += 5
					}
					if wave(i, t) && r.Float64() < 0.6 {
						v += 7 + 3*r.NormFloat64()
					}
					return v
				})
				return sensors[i]
			}
			normal, attack := dataset(j.Scenario)
			stream := make([]flows.Sample, ticks+5)
			no, ao := (int(j.Seed)*1009+i*ticks)%len(normal), (int(j.Seed)*503+i*300)%len(attack)
			for t := range stream {
				if wave(i, t) {
					stream[t] = attack[(ao+t)%len(attack)]
				} else {
					stream[t] = normal[(no+t)%len(normal)]
				}
			}
			tr := &flows.Translator{Samples: stream, WarmupN: warm}
			attacked[i] = func() bool { return tr.Last.Attack }
			return tr
		},
		func(i int, a *agent.Agent) {
			configure("m11", a, 30)
			if j.Arm != "none" {
				a.WithLessons(j.Arm == "shared")
			}
		})
	defer n.Close()
	var tpr, fpr, alertF ratio
	for i, a := range n.Agents {
		i, t := i, 0
		a.OnTick = func(a *agent.Agent, _ time.Time) {
			t++
			if t < 250 || t > ticks {
				return
			}
			watch := a.State.Status >= agent.StatusWatching
			if attacked[i]() {
				tpr.add(watch)
			} else {
				fpr.add(watch)
				alertF.add(a.State.Status == agent.StatusAlert)
			}
		}
	}
	n.Run((ticks + 2) * 100 * time.Millisecond)
	m := metrics{}
	tpr.put(m, "wave2_tpr_watch")
	fpr.put(m, "wave2_fpr_watch")
	alertF.put(m, "wave2_fpr_alert")
	tp, fp, fn := float64(tpr.num), float64(fpr.num), float64(tpr.den-tpr.num)
	m["wave2_f1_watch"] = 2 * tp / (2*tp + fp + fn)
	return m
}

type sensorFunc func() float64

func (f sensorFunc) Read() float64 { return f() }

// runOrg: 12 agents. "sentinels4" fixes four agents as watchers and eight
// as workers, "workers" makes everyone a worker, "adaptive" lets roles
// follow demand (Milestone 15).
func runOrg(j job) metrics {
	const nodes = 12
	c := netCfg(nodes, j.Seed)
	if j.Scenario == "loss20" {
		c.Loss = 0.2
	}
	n := sim.New(c, calmSensors(j.Seed), func(i int, a *agent.Agent) {
		a.WithSelfHealing().WithTasks(0, 1, nil).WithOrganization()
		w, s := agent.RoleWorker, agent.RoleSentinel
		switch {
		case j.Arm == "workers" || (j.Arm == "sentinels4" && i >= 4):
			a.Org.FixedRole = &w
		case j.Arm == "sentinels4":
			a.Org.FixedRole = &s
		}
	})
	defer n.Close()
	burst := func() {
		for k := 0; k < 72; k++ {
			n.Agents[k%nodes].Board.Submit(agent.Task{ID: fmt.Sprintf("b%02d", k), Work: 2}, n.Now())
		}
	}
	m := metrics{}
	agree := func() string {
		leader := ""
		for i, a := range n.Agents {
			if n.Down[i] {
				continue
			}
			l := a.Leader()
			if l == "" || (leader != "" && l != leader) {
				return ""
			}
			leader = l
		}
		for i := range n.Agents {
			if sim.ID(i) == leader && !n.Down[i] {
				return leader
			}
		}
		return ""
	}
	var agreed, sentinelIdle ratio
	crashed := time.Duration(0)
	first := time.Duration(0)
	n.Every(time.Second, 100*time.Millisecond, func() {
		ok := agree() != ""
		if ok && first == 0 {
			first = n.Elapsed()
			m["first_leader_s"] = first.Seconds()
		}
		if n.Elapsed() > 15*time.Second && crashed == 0 {
			agreed.add(ok)
		}
		if crashed > 0 && ok {
			if _, done := m["new_leader_s"]; !done {
				m["new_leader_s"] = (n.Elapsed() - crashed).Seconds()
			}
		}
		if n.Elapsed() > 5*time.Second && n.Elapsed() < 20*time.Second {
			for _, a := range n.Agents {
				sentinelIdle.add(a.Role() == agent.RoleSentinel)
			}
		}
	})
	if j.Scenario == "crash" {
		n.At(30*time.Second, func() {
			for i := range n.Agents {
				if sim.ID(i) == n.Agents[nodes-1].Leader() {
					n.Down[i] = true
					crashed = n.Elapsed()
				}
			}
		})
	}
	if j.Scenario == "burst" {
		n.At(20*time.Second, func() {
			for i := 8; i < 12; i++ { // four of the fixed arm's workers die as work arrives
				n.Down[i] = true
			}
			burst()
		})
		n.Every(20*time.Second, 100*time.Millisecond, func() {
			if _, ok := m["burst_makespan_s"]; ok {
				return
			}
			recs := n.Agents[0].Board.Records()
			for _, r := range recs {
				if r.State != agent.TaskDone {
					return
				}
			}
			if len(recs) >= 72*8/12 && n.Elapsed() > 22*time.Second {
				m["burst_makespan_s"] = n.Elapsed().Seconds() - 20
			}
		})
	}
	n.Run(90 * time.Second)
	agreed.put(m, "one_leader_frac")
	sentinelIdle.put(m, "watching_when_idle_frac")
	ch := 0
	for _, a := range n.Agents {
		ch += a.Org.Changes
	}
	m["leader_changes_per_node"] = float64(ch) / nodes
	return m
}

// runAttack: 8 honest agents, one of them (node 2) with a real, lone
// anomaly from 100s to 130s. The attack starts at 90s, once a guard
// without a roster has had time to know the honest peers.
func runAttack(j job) metrics {
	const nodes, victim, hot = 8, 3, 2
	from, until := 100*time.Second, 130*time.Second
	key := func(k int) agent.Identity {
		seed := make([]byte, ed25519.SeedSize)
		seed[0], seed[1], seed[2] = byte(k), byte(k>>8), byte(j.Seed)
		id, err := agent.IdentityFromSeed(seed)
		if err != nil {
			panic(err)
		}
		return id
	}
	roster := map[string]ed25519.PublicKey{}
	for i := 0; i < nodes; i++ {
		roster[sim.ID(i)] = key(i).Public
	}
	var n *sim.Net
	n = sim.New(netCfg(nodes, j.Seed), func(i int) agent.Sensor {
		base := agent.NewSeededSyntheticSensor(10, 1, 0.02, 8, j.Seed*100+int64(i))
		return offsetSensor{base, func() float64 {
			if i == hot && n != nil && n.Elapsed() >= from && n.Elapsed() < until {
				return 9
			}
			return 0
		}}
	}, func(i int, a *agent.Agent) {
		configure("m11", a, 50)
		a.WithTasks(0, 1, nil)
		switch j.Arm {
		case "guard":
			a.WithGuard(key(i), nil)
		case "roster":
			a.WithGuard(key(i), roster)
		}
	})
	defer n.Close()

	var taped []agent.Heartbeat
	send := func(k int, hb agent.Heartbeat) {
		hb.Timestamp = n.Now()
		if j.Arm != "open" {
			key(1000 + k).Sign(&hb)
		}
		n.Inject(fmt.Sprintf("evil:%d", k), hb)
	}
	n.Filter = func(f, t int, hb *agent.Heartbeat) bool {
		if j.Scenario == "replay" && f == hot && t == 0 && hb.Status == "ALERT" && len(taped) < 50 {
			taped = append(taped, *hb)
		}
		return true
	}
	start := 90 * time.Second
	switch j.Scenario {
	case "impersonate":
		n.Every(start, 100*time.Millisecond, func() {
			send(0, agent.Heartbeat{ID: sim.ID(victim), Status: "ALERT", DangerScore: 0.95})
		})
	case "replay":
		// The hot node's real alarms, repeated after it has recovered.
		k := 0
		n.Every(until+5*time.Second, 100*time.Millisecond, func() {
			if len(taped) > 0 {
				hb := taped[k%len(taped)]
				if j.Arm == "open" {
					hb.Timestamp = n.Now() // nothing stops an unsigned packet being re-dated
				}
				n.Inject("evil:0", hb)
				k++
			}
		})
	case "sybil_alarm", "sybil_calm":
		hb := agent.Heartbeat{Status: "ALERT", DangerScore: 0.95}
		if j.Scenario == "sybil_calm" {
			hb = agent.Heartbeat{Status: "CALM", DangerScore: 0}
		}
		n.Every(start, 200*time.Millisecond, func() {
			for k := 0; k < 24; k++ {
				h := hb
				h.ID = fmt.Sprintf("node-%02d", 50+k)
				send(k, h)
			}
		})
	case "hoard":
		n.Every(start, 200*time.Millisecond, func() {
			hb := agent.Heartbeat{ID: "node-50", Status: "CALM", Load: &agent.LoadReport{Rate: 100}}
			for _, r := range n.Agents[0].Board.Records() {
				if r.State < agent.TaskDone && len(hb.Tasks) < 12 {
					r.State, r.Claimant, r.Bid, r.Beat, r.Epoch = agent.TaskClaimed, "node-50", 0, int(n.Elapsed()/time.Millisecond), r.Epoch+1
					hb.Tasks = append(hb.Tasks, r)
				}
			}
			send(0, hb)
		})
	}
	for k := 0; k < 24; k++ {
		k := k
		n.At(from+time.Duration(k)*500*time.Millisecond, func() {
			n.Agents[k%nodes].Board.Submit(agent.Task{ID: fmt.Sprintf("t%02d", k), Work: 1}, n.Now())
		})
	}
	var detect, falseWatch, falseAlert, shunned, stale ratio
	for i, a := range n.Agents {
		i := i
		a.OnTick = func(a *agent.Agent, _ time.Time) {
			e := n.Elapsed()
			if e < start {
				return
			}
			s := a.State.Status
			switch {
			case i == hot && e >= from+2*time.Second && e < until:
				detect.add(s == agent.StatusAlert)
			case i != hot:
				falseWatch.add(s >= agent.StatusWatching)
				falseAlert.add(s == agent.StatusAlert)
			}
			if i != victim {
				shunned.add(a.Planner.Quarantined(agent.EntityID(sim.ID(victim)), n.Now()))
			}
			if e > until+8*time.Second && i != hot {
				adv := a.Advise(agent.EntityID(sim.ID(hot)))
				stale.add(adv.Recommendation == agent.AdviseEscalate)
			}
		}
	}
	n.Run(170 * time.Second)
	m := metrics{}
	detect.put(m, "real_anomaly_alerted")
	falseWatch.put(m, "honest_false_watch")
	falseAlert.put(m, "honest_false_alert")
	shunned.put(m, "innocent_victim_quarantined")
	stale.put(m, "recovered_node_still_blamed")
	done := 0
	for _, r := range n.Agents[1].Board.Records() {
		if r.State == agent.TaskDone {
			done++
		}
	}
	m["tasks_done_frac"] = float64(done) / 24
	return m
}
