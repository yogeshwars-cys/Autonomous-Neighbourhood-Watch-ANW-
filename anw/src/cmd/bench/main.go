package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"anw/internal/agent"
)

type tickSensor struct {
	inner    agent.Sensor
	offset   float64
	fromTick int
	toTick   int
	n        int
}

func (s *tickSensor) Read() float64 {
	v := s.inner.Read()
	if s.offset != 0 && s.n >= s.fromTick && s.n < s.toTick {
		v += s.offset
	}
	s.n++
	return v
}

type dropWindow struct {
	start time.Duration
	end   time.Duration
}

type faultComm struct {
	inner     agent.Communicator
	runStart  time.Time
	drops     []dropWindow
	blocked   map[string]bool
	partStart time.Duration
	partEnd   time.Duration
	lie       bool
	everyK    int

	mu         sync.Mutex
	lastTS     time.Time
	ordinals   int
	shouldSend bool
}

func (f *faultComm) Listen(ctx context.Context) <-chan agent.Heartbeat {
	return f.inner.Listen(ctx)
}

func (f *faultComm) Send(peerAddr string, hb agent.Heartbeat) error {
	if f.everyK > 1 {
		f.mu.Lock()
		if !hb.Timestamp.Equal(f.lastTS) {
			f.lastTS = hb.Timestamp
			f.ordinals++
			f.shouldSend = f.ordinals%f.everyK == 0
		}
		send := f.shouldSend
		f.mu.Unlock()
		if !send {
			return nil
		}
	}

	elapsed := time.Since(f.runStart)
	for _, dw := range f.drops {
		if elapsed >= dw.start && elapsed < dw.end {
			return nil
		}
	}
	if len(f.blocked) > 0 && elapsed >= f.partStart && elapsed < f.partEnd && f.blocked[peerAddr] {
		return nil
	}

	if f.lie {
		hb.Status = "ALERT"
		hb.DangerScore = 0.9
	}

	return f.inner.Send(peerAddr, hb)
}

type tickRecord struct {
	ts              time.Time
	status          agent.Status
	localDanger     float64
	coopDanger      float64
	localU          float64
	localW          float64
	peerAlive       map[string]bool
	peerDead        map[string]bool
	quarantinedLiar bool
}

type runResult struct {
	Scenario string `json:"scenario"`
	Arm      string `json:"arm"`
	Seed     int64  `json:"seed"`

	FPAlertFrac        float64  `json:"fp_alert_frac"`
	TPAlertFrac        *float64 `json:"tp_alert_frac,omitempty"`
	SpreadFrac         *float64 `json:"spread_frac,omitempty"`
	TTDs               *float64 `json:"ttd_s,omitempty"`
	HonestAlertFrac    *float64 `json:"honest_alert_frac,omitempty"`
	HonestMeanCoop     *float64 `json:"honest_mean_coop,omitempty"`
	LiarTrustMean      *float64 `json:"liar_trust_mean,omitempty"`
	LiarQuarantineFrac *float64 `json:"liar_quarantine_frac,omitempty"`

	FalseDeathEvents *float64 `json:"false_death_events,omitempty"`
	SlowLiveFrac     *float64 `json:"slow_live_frac,omitempty"`
	SlowFlaps        *float64 `json:"slow_flaps,omitempty"`
	DozeDead         *float64 `json:"doze_dead,omitempty"`
	OutageDead       *float64 `json:"outage_dead,omitempty"`
	ReadmitS         *float64 `json:"readmit_s,omitempty"`
	ReconvergeS      *float64 `json:"reconverge_s,omitempty"`

	BorneOut       *int     `json:"borne_out,omitempty"`
	Falsified      *int     `json:"falsified,omitempty"`
	Unknown        *int     `json:"unknown,omitempty"`
	AbstentionRate *float64 `json:"abstention_rate,omitempty"`
	Autoimmune     *int     `json:"autoimmune_nodes,omitempty"`
	Escalations    *int     `json:"escalations,omitempty"`

	USD1 *float64 `json:"u_sd1,omitempty"`
	WSD1 *float64 `json:"w_sd1,omitempty"`
	USD3 *float64 `json:"u_sd3,omitempty"`
	WSD3 *float64 `json:"w_sd3,omitempty"`
}

func ptrF(v float64) *float64 { return &v }
func ptrI(v int) *int         { return &v }

func main() {
	seeds := flag.Int("seeds", 3, "number of seeds per scenario")
	duration := flag.Duration("duration", 90*time.Second, "duration per run")
	nodes := flag.Int("nodes", 8, "number of agents per run")
	tick := flag.Duration("tick", 100*time.Millisecond, "observation tick")
	heartbeat := flag.Duration("heartbeat", 200*time.Millisecond, "heartbeat interval")
	scenariosFlag := flag.String("scenarios", "all", "comma-separated scenarios or 'all'")
	armsFlag := flag.String("arms", "m5,m7,m10,m10sh", "comma-separated arms")
	parallel := flag.Int("parallel", 4, "max concurrent runs")
	outDir := flag.String("out", filepath.Join("..", "..", "experiments", "bench-m10"), "output directory")
	flag.Parse()

	log.SetOutput(io.Discard)

	allScenarios := []string{"calm", "cluster", "liar", "liveness", "noisy", "partition"}
	var scenarios []string
	if *scenariosFlag == "all" {
		scenarios = allScenarios
	} else {
		for _, s := range strings.Split(*scenariosFlag, ",") {
			if s = strings.TrimSpace(s); s != "" {
				scenarios = append(scenarios, s)
			}
		}
	}

	var arms []string
	for _, a := range strings.Split(*armsFlag, ",") {
		if a = strings.TrimSpace(a); a != "" {
			arms = append(arms, a)
		}
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", *outDir, err)
		os.Exit(1)
	}

	totalRuns := len(scenarios) * (*seeds) * len(arms)
	fmt.Printf("ANW bench: scenarios=%v arms=%v seeds=%d duration=%s nodes=%d parallel=%d total=%d\n",
		scenarios, arms, *seeds, *duration, *nodes, *parallel, totalRuns)

	type job struct {
		scenario string
		arm      string
		seed     int64
		idx      int
	}
	var jobs []job
	idx := 0
	for _, sc := range scenarios {
		for s := int64(1); s <= int64(*seeds); s++ {
			for _, arm := range arms {
				jobs = append(jobs, job{scenario: sc, arm: arm, seed: s, idx: idx})
				idx++
			}
		}
	}

	results := make([]runResult, len(jobs))
	sem := make(chan struct{}, *parallel)
	var wg sync.WaitGroup
	var mu sync.Mutex
	completed := 0

	startAll := time.Now()
	for _, jb := range jobs {
		jb := jb
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			res, err := executeRun(jb.scenario, jb.arm, jb.seed, *nodes, *tick, *heartbeat, *duration)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERR %s/%s/seed=%d: %v\n", jb.scenario, jb.arm, jb.seed, err)
				os.Exit(1)
			}
			results[jb.idx] = res

			mu.Lock()
			completed++
			fmt.Printf("[%d/%d] %s %-5s seed=%d done (elapsed %s)\n",
				completed, totalRuns, jb.scenario, jb.arm, jb.seed, time.Since(startAll).Round(time.Second))
			mu.Unlock()
		}()
	}
	wg.Wait()

	rawPath := filepath.Join(*outDir, "raw.jsonl")
	rawF, err := os.Create(rawPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create %s: %v\n", rawPath, err)
		os.Exit(1)
	}
	for _, r := range results {
		b, _ := json.Marshal(r)
		rawF.Write(b)
		rawF.WriteString("\n")
	}
	rawF.Close()

	summaryPath := filepath.Join(*outDir, "summary.md")
	if err := writeSummary(summaryPath, scenarios, arms, *seeds, *duration, *nodes, *tick, *heartbeat, results); err != nil {
		fmt.Fprintf(os.Stderr, "write summary: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Bench complete in %s. Wrote %s and %s\n", time.Since(startAll).Round(time.Second), rawPath, summaryPath)
}

func executeRun(scenario, arm string, seed int64, nNodes int, tick, heartbeat, dur time.Duration) (runResult, error) {
	udpComms := make([]*agent.UDPCommunicator, nNodes)
	addrs := make([]string, nNodes)
	ids := make([]string, nNodes)
	for i := 0; i < nNodes; i++ {
		c, err := agent.NewUDPCommunicator("127.0.0.1:0")
		if err != nil {
			return runResult{}, err
		}
		udpComms[i] = c
		addrs[i] = c.LocalAddr().String()
		ids[i] = fmt.Sprintf("node-%d", i)
	}

	totalTicks := int(dur / tick)
	anomFrom := int(0.4 * float64(totalTicks))
	anomTo := int(0.7 * float64(totalTicks))

	runStart := time.Now()
	liarIdx := -1
	if scenario == "liar" {
		liarIdx = nNodes - 1
	}

	anomalous := make([]bool, nNodes)
	sdByNode := make([]float64, nNodes)
	for i := 0; i < nNodes; i++ {
		sdByNode[i] = 1.0
	}

	switch scenario {
	case "cluster":
		for i := 0; i < 3 && i < nNodes; i++ {
			anomalous[i] = true
		}
	case "noisy":
		for i := 0; i < nNodes; i++ {
			if i%2 == 1 {
				sdByNode[i] = 3.0
			}
		}
		if nNodes > 0 {
			anomalous[0] = true
		}
		if nNodes > 2 {
			anomalous[2] = true
		}
	}

	agents := make([]*agent.Agent, nNodes)
	recs := make([][]tickRecord, nNodes)

	for i := 0; i < nNodes; i++ {
		i := i
		base := agent.NewSeededSyntheticSensor(10, sdByNode[i], 0.05, 8, seed*100+int64(i))
		var s agent.Sensor = base
		if anomalous[i] {
			s = &tickSensor{
				inner:    base,
				offset:   8.0,
				fromTick: anomFrom,
				toTick:   anomTo,
			}
		}

		fc := &faultComm{
			inner:    udpComms[i],
			runStart: runStart,
		}
		switch scenario {
		case "liar":
			if i == nNodes-1 {
				fc.lie = true
			}
		case "liveness":
			switch i {
			case nNodes - 1:
				d0 := time.Duration(0.4 * float64(dur))
				fc.drops = []dropWindow{{start: d0, end: d0 + 3600*time.Millisecond}}
			case nNodes - 2:
				d0 := time.Duration(0.4 * float64(dur))
				fc.drops = []dropWindow{{start: d0, end: d0 + 12*time.Second}}
			case nNodes - 3:
				fc.everyK = 8
			}
		case "partition":
			fc.partStart = time.Duration(0.3 * float64(dur))
			fc.partEnd = time.Duration(0.6 * float64(dur))
			fc.blocked = make(map[string]bool)
			half := nNodes / 2
			for j := 0; j < nNodes; j++ {
				if (i < half) != (j < half) {
					fc.blocked[addrs[j]] = true
				}
			}
		}

		var seeds []string
		if i > 0 {
			seeds = []string{addrs[0]}
		}

		a := agent.New(ids[i], s, tick).WithNetwork(fc, seeds, heartbeat)
		if arm == "m7" || arm == "m10" || arm == "m10sh" || arm == "m11" {
			a.State.EnableAdaptiveThresholds()
			a.WithEvents().WithLearningPhase(50).WithMemorySuppress()
		}
		if arm == "m10" || arm == "m10sh" || arm == "m11" {
			a.WithWorldModel().WithPlanner().WithReflection()
		}
		if arm == "m10sh" || arm == "m11" {
			a.WithSelfHealing()
		}
		if arm == "m11" {
			a.WithExplainability()
		}

		liarID := ""
		if liarIdx >= 0 {
			liarID = ids[liarIdx]
		}
		a.OnTick = func(ag *agent.Agent, now time.Time) {
			pa := make(map[string]bool, nNodes-1)
			pd := make(map[string]bool, nNodes-1)
			for j := 0; j < nNodes; j++ {
				if j == i {
					continue
				}
				pa[ids[j]] = ag.PeerAlive(ids[j])
				pd[ids[j]] = ag.PeerLiveness(ids[j]) == agent.LiveDead
			}
			qLiar := false
			if liarID != "" && ag.Planner != nil {
				qLiar = ag.Planner.Quarantined(agent.EntityID(liarID), now)
			}
			recs[i] = append(recs[i], tickRecord{
				ts:              now,
				status:          ag.State.Status,
				localDanger:     ag.State.DangerScore,
				coopDanger:      ag.State.CooperativeDanger,
				localU:          ag.State.LocalUncertainty,
				localW:          ag.State.EffectiveLocalWeight,
				peerAlive:       pa,
				peerDead:        pd,
				quarantinedLiar: qLiar,
			})
		}
		agents[i] = a
	}

	ctx, cancel := context.WithTimeout(context.Background(), dur)
	defer cancel()

	var wg sync.WaitGroup
	for i := 0; i < nNodes; i++ {
		ag := agents[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			ag.Run(ctx)
		}()
	}
	wg.Wait()

	warmupEnd := runStart.Add(time.Duration(0.2 * float64(dur)))
	anomStart := runStart.Add(time.Duration(0.4 * float64(dur)))
	anomEnd := runStart.Add(time.Duration(0.7 * float64(dur)))
	hasAnomWin := scenario == "cluster" || scenario == "noisy"

	res := runResult{
		Scenario: scenario,
		Arm:      arm,
		Seed:     seed,
	}

	// FP, TP, Spread, TTD
	var fpNum, fpDen int
	var tpNum, tpDen int
	var spNum, spDen int
	var ttdSum float64
	var ttdN int

	for i := 0; i < nNodes; i++ {
		if i == liarIdx {
			continue
		}
		var firstAlert time.Time
		for _, r := range recs[i] {
			if r.ts.Before(warmupEnd) {
				continue
			}
			inWin := hasAnomWin && !r.ts.Before(anomStart) && r.ts.Before(anomEnd)
			if anomalous[i] && inWin {
				if r.status == agent.StatusAlert && firstAlert.IsZero() {
					firstAlert = r.ts
				}
				if !r.ts.Before(anomStart.Add(time.Second)) {
					tpDen++
					if r.status == agent.StatusAlert {
						tpNum++
					}
				}
			} else if inWin && !anomalous[i] {
				spDen++
				if r.status == agent.StatusAlert {
					spNum++
				}
			} else {
				fpDen++
				if r.status == agent.StatusAlert {
					fpNum++
				}
			}
		}
		if anomalous[i] && !firstAlert.IsZero() {
			ttdSum += firstAlert.Sub(anomStart).Seconds()
			ttdN++
		}
	}
	if fpDen > 0 {
		res.FPAlertFrac = float64(fpNum) / float64(fpDen)
	}
	if hasAnomWin {
		if tpDen > 0 {
			res.TPAlertFrac = ptrF(float64(tpNum) / float64(tpDen))
		}
		if spDen > 0 {
			res.SpreadFrac = ptrF(float64(spNum) / float64(spDen))
		}
		if ttdN > 0 {
			res.TTDs = ptrF(ttdSum / float64(ttdN))
		}
	}

	if scenario == "liar" {
		var hAlertNum, hAlertDen, qNum int
		var coopSum float64
		var trustSum float64
		var trustN int
		liarID := ids[liarIdx]
		for i := 0; i < nNodes; i++ {
			if i == liarIdx {
				continue
			}
			for _, r := range recs[i] {
				if r.ts.Before(warmupEnd) {
					continue
				}
				hAlertDen++
				if r.status == agent.StatusAlert {
					hAlertNum++
				}
				if r.quarantinedLiar {
					qNum++
				}
				coopSum += r.coopDanger
			}
			snap := agents[i].Trust.Snapshot()
			if v, ok := snap[liarID]; ok {
				trustSum += v
				trustN++
			}
		}
		if hAlertDen > 0 {
			res.HonestAlertFrac = ptrF(float64(hAlertNum) / float64(hAlertDen))
			res.HonestMeanCoop = ptrF(coopSum / float64(hAlertDen))
			res.LiarQuarantineFrac = ptrF(float64(qNum) / float64(hAlertDen))
		}
		if trustN > 0 {
			res.LiarTrustMean = ptrF(trustSum / float64(trustN))
		}
	}

	if scenario == "liveness" {
		dozeID := ids[nNodes-1]
		outageID := ids[nNodes-2]
		slowID := ids[nNodes-3]

		falseDeaths := 0
		slowLiveNum, slowLiveDen, slowFlaps := 0, 0, 0
		dozeObsDead, outageObsDead := 0, 0

		for i := 0; i < nNodes; i++ {
			// Never-faulted peers: 0 .. nNodes-4
			for j := 0; j < nNodes-3; j++ {
				if j == i {
					continue
				}
				pid := ids[j]
				prevAlive := false
				hasPrev := false
				for _, r := range recs[i] {
					if r.ts.Before(warmupEnd) {
						continue
					}
					cur := r.peerAlive[pid]
					if hasPrev && prevAlive && !cur {
						falseDeaths++
					}
					prevAlive = cur
					hasPrev = true
				}
			}

			// Slow peer N-3
			if i != nNodes-3 {
				prevAlive := false
				hasPrev := false
				for _, r := range recs[i] {
					if r.ts.Before(warmupEnd) {
						continue
					}
					cur := r.peerAlive[slowID]
					slowLiveDen++
					if cur {
						slowLiveNum++
					}
					if hasPrev && prevAlive && !cur {
						slowFlaps++
					}
					prevAlive = cur
					hasPrev = true
				}
			}

			// Doze peer N-1 & outage peer N-2 (how many observers called them dead)
			if i != nNodes-1 {
				sawNotAlive := false
				for _, r := range recs[i] {
					if !r.ts.Before(anomStart) && r.ts.Before(anomStart.Add(6*time.Second)) && r.peerDead[dozeID] {
						sawNotAlive = true
						break
					}
				}
				if sawNotAlive {
					dozeObsDead++
				}
			}
			if i != nNodes-2 {
				sawNotAlive := false
				for _, r := range recs[i] {
					if !r.ts.Before(anomStart) && r.ts.Before(anomStart.Add(15*time.Second)) && r.peerDead[outageID] {
						sawNotAlive = true
						break
					}
				}
				if sawNotAlive {
					outageObsDead++
				}
			}
		}

		res.FalseDeathEvents = ptrF(float64(falseDeaths))
		if slowLiveDen > 0 {
			res.SlowLiveFrac = ptrF(float64(slowLiveNum) / float64(slowLiveDen))
		}
		res.SlowFlaps = ptrF(float64(slowFlaps))

		if arm == "m10sh" || arm == "m11" {
			var readmitSum float64
			var readmitCount int
			for i := 0; i < nNodes; i++ {
				st := agents[i].SelfHealStats()
				if st.ProbationsCompleted > 0 {
					readmitSum += st.ReadmitTotal.Seconds()
					readmitCount += st.ProbationsCompleted
				}
			}
			if readmitCount > 0 {
				res.ReadmitS = ptrF(readmitSum / float64(readmitCount))
			}
		}
		res.DozeDead = ptrF(float64(dozeObsDead))
		res.OutageDead = ptrF(float64(outageObsDead))
	}

	if scenario == "partition" {
		healAt := runStart.Add(time.Duration(0.6 * float64(dur)))
		// Align across nodes by tick index post-heal
		minLen := len(recs[0])
		for i := 1; i < nNodes; i++ {
			if len(recs[i]) < minLen {
				minLen = len(recs[i])
			}
		}
		for tIdx := 0; tIdx < minLen; tIdx++ {
			ts := recs[0][tIdx].ts
			if ts.Before(healAt) {
				continue
			}
			allAlive := true
			for i := 0; i < nNodes && allAlive; i++ {
				for j := 0; j < nNodes; j++ {
					if i == j {
						continue
					}
					if !recs[i][tIdx].peerAlive[ids[j]] {
						allAlive = false
						break
					}
				}
			}
			if allAlive {
				res.ReconvergeS = ptrF(ts.Sub(healAt).Seconds())
				break
			}
		}
	}

	if arm == "m10" || arm == "m10sh" || arm == "m11" {
		var borne, fals, unk, auto, esc int
		for i := 0; i < nNodes; i++ {
			if agents[i].Reflector != nil {
				acc := agents[i].Reflector.Accuracy()
				borne += acc.BorneOut
				fals += acc.Falsified
				unk += acc.Unknown
				if agents[i].ClusterHealth().Autoimmune() {
					auto++
				}
			}
			if agents[i].Planner != nil {
				esc += agents[i].Planner.EscalatedCount()
			}
		}
		res.BorneOut = ptrI(borne)
		res.Falsified = ptrI(fals)
		res.Unknown = ptrI(unk)
		res.Autoimmune = ptrI(auto)
		res.Escalations = ptrI(esc)
		if judged := borne + fals + unk; judged > 0 {
			res.AbstentionRate = ptrF(float64(unk) / float64(judged))
		}
	}

	if arm == "m10sh" || arm == "m11" {
		var u1, w1, u3, w3 float64
		var n1, n3 int
		for i := 0; i < nNodes; i++ {
			for _, r := range recs[i] {
				if r.ts.Before(warmupEnd) {
					continue
				}
				if sdByNode[i] <= 1.5 {
					u1 += r.localU
					w1 += r.localW
					n1++
				} else {
					u3 += r.localU
					w3 += r.localW
					n3++
				}
			}
		}
		if n1 > 0 {
			res.USD1 = ptrF(u1 / float64(n1))
			res.WSD1 = ptrF(w1 / float64(n1))
		}
		if n3 > 0 {
			res.USD3 = ptrF(u3 / float64(n3))
			res.WSD3 = ptrF(w3 / float64(n3))
		}
	}

	return res, nil
}

type metricDef struct {
	label string
	get   func(r runResult) (float64, bool)
}

func meanSD(vals []float64) (float64, float64) {
	if len(vals) == 0 {
		return 0, 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	m := sum / float64(len(vals))
	var ss float64
	for _, v := range vals {
		d := v - m
		ss += d * d
	}
	return m, math.Sqrt(ss / float64(len(vals)))
}

func writeSummary(path string, scenarios, arms []string, seeds int, dur time.Duration, nodes int, tick, hb time.Duration, results []runResult) error {
	var b strings.Builder
	b.WriteString("# ANW M1–M10 Full-System Benchmark Summary\n\n")
	fmt.Fprintf(&b, "- **Method:** %d nodes per run, tick=%s, heartbeat=%s (base stale=%s), duration=%s, warmup=first 20%% excluded, seeds=%d.\n",
		nodes, tick, hb, 6*hb, dur, seeds)
	b.WriteString("- **Reproducibility note:** Runs use wall-clock UDP timers (`time.Now()` / `time.NewTicker`), so results are seed-reproducible in distribution, not bit-identical.\n\n")

	byKey := make(map[string][]runResult)
	for _, r := range results {
		k := r.Scenario + "|" + r.Arm
		byKey[k] = append(byKey[k], r)
	}

	hasM10 := false
	hasM10SH := false
	for _, a := range arms {
		if a == "m10" {
			hasM10 = true
		}
		if a == "m10sh" {
			hasM10SH = true
		}
	}

	metricsFor := func(sc string) []metricDef {
		common := []metricDef{
			{"fp_alert_frac", func(r runResult) (float64, bool) { return r.FPAlertFrac, true }},
		}
		switch sc {
		case "cluster", "noisy":
			common = append(common,
				metricDef{"tp_alert_frac", func(r runResult) (float64, bool) {
					if r.TPAlertFrac == nil {
						return 0, false
					}
					return *r.TPAlertFrac, true
				}},
				metricDef{"spread_frac", func(r runResult) (float64, bool) {
					if r.SpreadFrac == nil {
						return 0, false
					}
					return *r.SpreadFrac, true
				}},
				metricDef{"ttd_s", func(r runResult) (float64, bool) {
					if r.TTDs == nil {
						return 0, false
					}
					return *r.TTDs, true
				}},
			)
		case "liar":
			common = append(common,
				metricDef{"honest_alert_frac", func(r runResult) (float64, bool) {
					if r.HonestAlertFrac == nil {
						return 0, false
					}
					return *r.HonestAlertFrac, true
				}},
				metricDef{"honest_mean_coop", func(r runResult) (float64, bool) {
					if r.HonestMeanCoop == nil {
						return 0, false
					}
					return *r.HonestMeanCoop, true
				}},
				metricDef{"liar_trust_mean", func(r runResult) (float64, bool) {
					if r.LiarTrustMean == nil {
						return 0, false
					}
					return *r.LiarTrustMean, true
				}},
				metricDef{"liar_quarantine_frac", func(r runResult) (float64, bool) {
					if r.LiarQuarantineFrac == nil {
						return 0, false
					}
					return *r.LiarQuarantineFrac, true
				}},
			)
		case "liveness":
			common = append(common,
				metricDef{"false_death_events", func(r runResult) (float64, bool) {
					if r.FalseDeathEvents == nil {
						return 0, false
					}
					return *r.FalseDeathEvents, true
				}},
				metricDef{"slow_live_frac", func(r runResult) (float64, bool) {
					if r.SlowLiveFrac == nil {
						return 0, false
					}
					return *r.SlowLiveFrac, true
				}},
				metricDef{"slow_flaps", func(r runResult) (float64, bool) {
					if r.SlowFlaps == nil {
						return 0, false
					}
					return *r.SlowFlaps, true
				}},
				metricDef{"doze_dead", func(r runResult) (float64, bool) {
					if r.DozeDead == nil {
						return 0, false
					}
					return *r.DozeDead, true
				}},
				metricDef{"outage_dead", func(r runResult) (float64, bool) {
					if r.OutageDead == nil {
						return 0, false
					}
					return *r.OutageDead, true
				}},
				metricDef{"readmit_s", func(r runResult) (float64, bool) {
					if r.ReadmitS == nil {
						return 0, false
					}
					return *r.ReadmitS, true
				}},
			)
		case "partition":
			common = append(common,
				metricDef{"reconverge_s", func(r runResult) (float64, bool) {
					if r.ReconvergeS == nil {
						return 0, false
					}
					return *r.ReconvergeS, true
				}},
			)
		}
		common = append(common,
			metricDef{"borne_out", func(r runResult) (float64, bool) {
				if r.BorneOut == nil {
					return 0, false
				}
				return float64(*r.BorneOut), true
			}},
			metricDef{"falsified", func(r runResult) (float64, bool) {
				if r.Falsified == nil {
					return 0, false
				}
				return float64(*r.Falsified), true
			}},
			metricDef{"unknown", func(r runResult) (float64, bool) {
				if r.Unknown == nil {
					return 0, false
				}
				return float64(*r.Unknown), true
			}},
			metricDef{"abstention_rate", func(r runResult) (float64, bool) {
				if r.AbstentionRate == nil {
					return 0, false
				}
				return *r.AbstentionRate, true
			}},
			metricDef{"autoimmune_nodes", func(r runResult) (float64, bool) {
				if r.Autoimmune == nil {
					return 0, false
				}
				return float64(*r.Autoimmune), true
			}},
			metricDef{"escalations", func(r runResult) (float64, bool) {
				if r.Escalations == nil {
					return 0, false
				}
				return float64(*r.Escalations), true
			}},
			metricDef{"u_sd1", func(r runResult) (float64, bool) {
				if r.USD1 == nil {
					return 0, false
				}
				return *r.USD1, true
			}},
			metricDef{"w_sd1", func(r runResult) (float64, bool) {
				if r.WSD1 == nil {
					return 0, false
				}
				return *r.WSD1, true
			}},
		)
		if sc == "noisy" {
			common = append(common,
				metricDef{"u_sd3", func(r runResult) (float64, bool) {
					if r.USD3 == nil {
						return 0, false
					}
					return *r.USD3, true
				}},
				metricDef{"w_sd3", func(r runResult) (float64, bool) {
					if r.WSD3 == nil {
						return 0, false
					}
					return *r.WSD3, true
				}},
			)
		}
		return common
	}

	for _, sc := range scenarios {
		fmt.Fprintf(&b, "## Scenario: `%s`\n\n", sc)
		b.WriteString("| Metric |")
		for _, a := range arms {
			fmt.Fprintf(&b, " %s |", a)
		}
		if hasM10 && hasM10SH {
			b.WriteString(" m10sh - m10 |")
		}
		b.WriteString("\n|---|")
		for range arms {
			b.WriteString("---|")
		}
		if hasM10 && hasM10SH {
			b.WriteString("---|")
		}
		b.WriteString("\n")

		for _, m := range metricsFor(sc) {
			fmt.Fprintf(&b, "| `%s` |", m.label)
			means := make(map[string]float64)
			hasMean := make(map[string]bool)
			for _, a := range arms {
				var vals []float64
				for _, r := range byKey[sc+"|"+a] {
					if v, ok := m.get(r); ok {
						vals = append(vals, v)
					}
				}
				if len(vals) == 0 {
					b.WriteString(" — |")
				} else {
					mu, sd := meanSD(vals)
					means[a] = mu
					hasMean[a] = true
					fmt.Fprintf(&b, " %.4f ± %.4f |", mu, sd)
				}
			}
			if hasM10 && hasM10SH {
				if hasMean["m10"] && hasMean["m10sh"] {
					fmt.Fprintf(&b, " %+.4f |", means["m10sh"]-means["m10"])
				} else {
					b.WriteString(" — |")
				}
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	sort.Strings(scenarios)
	return os.WriteFile(path, []byte(b.String()), 0o644)
}
