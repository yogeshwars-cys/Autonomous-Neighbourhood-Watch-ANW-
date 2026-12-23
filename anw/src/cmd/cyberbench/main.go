package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"anw/internal/agent"
	"anw/internal/flows"
)

type tickObs struct {
	attack bool
	status agent.Status
}

type benchMetrics struct {
	FPR_Alert float64
	TPR_Alert float64
	FPR_Watch float64
	TPR_Watch float64
	F1_Watch  float64
	F1_Alert  float64
	Traces    int
	TreeLogs  int
}

func runScenario(name, arm string, normal, attack []flows.Sample, interleaved bool, nNodes int) benchMetrics {
	const (
		totalTicks = 200
		warmup     = 40
		burstStart = 60
		burstEnd   = 140
		tick       = 15 * time.Millisecond
		heartbeat  = 30 * time.Millisecond
	)

	comms := make([]*agent.UDPCommunicator, nNodes)
	addrs := make([]string, nNodes)
	ids := make([]string, nNodes)
	for i := 0; i < nNodes; i++ {
		c, err := agent.NewUDPCommunicator("127.0.0.1:0")
		if err != nil {
			panic(err)
		}
		comms[i] = c
		addrs[i] = c.LocalAddr().String()
		ids[i] = fmt.Sprintf("node-%d", i)
	}

	agents := make([]*agent.Agent, nNodes)
	sensors := make([]*flows.Translator, nNodes)
	recs := make([][]tickObs, nNodes)

	for i := 0; i < nNodes; i++ {
		i := i
		stream := make([]flows.Sample, totalTicks)
		normOff := (i * totalTicks) % len(normal)
		atkOff := (i * 100) % len(attack)
		for t := 0; t < totalTicks; t++ {
			if i < 3 && t >= burstStart && t < burstEnd && (!interleaved || t%2 == 0) {
				stream[t] = attack[(atkOff+t)%len(attack)]
			} else {
				stream[t] = normal[(normOff+t)%len(normal)]
			}
		}
		sensors[i] = &flows.Translator{Samples: stream, WarmupN: 40}

		var seeds []string
		if i > 0 {
			seeds = []string{addrs[0]}
		}
		a := agent.New(ids[i], sensors[i], tick).WithNetwork(comms[i], seeds, heartbeat)
		if arm == "m7" || arm == "m10" || arm == "m10sh" || arm == "m11" {
			a.State.EnableAdaptiveThresholds()
			a.WithEvents().WithLearningPhase(30).WithMemorySuppress()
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
		a.OnTick = func(ag *agent.Agent, now time.Time) {
			recs[i] = append(recs[i], tickObs{
				attack: sensors[i].Last.Attack,
				status: ag.State.Status,
			})
		}
		agents[i] = a
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(totalTicks+5)*tick)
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

	var tpA, fpA, fnA, tnA int
	var tpW, fpW, fnW, tnW int
	for i := 0; i < nNodes; i++ {
		for t, r := range recs[i] {
			if t < warmup {
				continue
			}
			predA := r.status == agent.StatusAlert
			predW := r.status >= agent.StatusWatching
			if r.attack {
				if predA {
					tpA++
				} else {
					fnA++
				}
				if predW {
					tpW++
				} else {
					fnW++
				}
			} else {
				if predA {
					fpA++
				} else {
					tnA++
				}
				if predW {
					fpW++
				} else {
					tnW++
				}
			}
		}
	}

	f1 := func(tp, fp, fn int) float64 {
		d := 2*tp + fp + fn
		if d == 0 {
			return 0
		}
		return float64(2*tp) / float64(d)
	}
	rate := func(num, den int) float64 {
		if den == 0 {
			return 0
		}
		return float64(num) / float64(den)
	}

	var traces, treeLogs int
	if arm == "m11" {
		for i := 0; i < nNodes; i++ {
			if agents[i].Explainer != nil {
				ts := agents[i].Explainer.Traces()
				traces += len(ts)
				for _, tr := range ts {
					if tr.TreeLog != "" {
						treeLogs++
					}
				}
			}
		}
	}

	return benchMetrics{
		FPR_Alert: rate(fpA, fpA+tnA),
		TPR_Alert: rate(tpA, tpA+fnA),
		FPR_Watch: rate(fpW, fpW+tnW),
		TPR_Watch: rate(tpW, tpW+fnW),
		F1_Alert:  f1(tpA, fpA, fnA),
		F1_Watch:  f1(tpW, fpW, fnW),
		Traces:    traces,
		TreeLogs:  treeLogs,
	}
}

func main() {
	unswPath := flag.String("unsw", `D:\Downloads\projects\SSE - Semantic Split Entropy Gating\data\unsw-nb15\test.csv`, "path to UNSW-NB15 test.csv")
	nslPath := flag.String("nsl", `D:\Downloads\projects\SAFIRE\SAFE-engine-\data_real\nslkdd\KDDTest+.txt`, "path to NSL-KDD KDDTest+.txt")
	outPath := flag.String("out", filepath.Join("..", "..", "experiments", "bench-cyber", "summary.md"), "output markdown path")
	flag.Parse()

	log.SetOutput(io.Discard)

	unswNorm, unswAtk, err := flows.LoadUNSW(*unswPath, 5000, 5000)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load UNSW: %v\n", err)
		os.Exit(1)
	}
	nslNorm, nslAtk, err := flows.LoadNSL(*nslPath, 5000, 5000)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load NSL-KDD: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Loaded UNSW-NB15 (%d normal, %d attack) and NSL-KDD (%d normal, %d attack)\n",
		len(unswNorm), len(unswAtk), len(nslNorm), len(nslAtk))

	type scDef struct {
		name        string
		normal      []flows.Sample
		attack      []flows.Sample
		interleaved bool
	}
	scenarios := []scDef{
		{"unsw_burst", unswNorm, unswAtk, false},
		{"unsw_interleaved", unswNorm, unswAtk, true},
		{"nsl_burst", nslNorm, nslAtk, false},
	}
	arms := []string{"m5", "m10", "m10sh", "m11"}

	var b strings.Builder
	b.WriteString("# ANW Zero-Shot Cyber Dataset Benchmark (UNSW-NB15 & NSL-KDD with FlowTranslator)\n\n")
	b.WriteString("- **Setup:** 8 UDP nodes, 200 flows/node (`tick=15ms`, `heartbeat=30ms`, warmup=40 ticks, burst=ticks 60..140 on nodes 0..2).\n")
	b.WriteString("- **Translator:** Unsupervised per-feature robust z-score (median/MAD calibrated on ticks 0..29, top-5 feature mean), zero labels.\n\n")

	for _, sc := range scenarios {
		fmt.Printf("\n=== %s ===\n", sc.name)
		fmt.Fprintf(&b, "## Scenario: `%s`\n\n", sc.name)
		b.WriteString("| Arm | TPR (Watch+) | FPR (Watch+) | F1 (Watch+) | TPR (Alert) | FPR (Alert) | F1 (Alert) | M11 Traces |\n")
		b.WriteString("|---|---|---|---|---|---|---|---|\n")
		for _, arm := range arms {
			m := runScenario(sc.name, arm, sc.normal, sc.attack, sc.interleaved, 8)
			line := fmt.Sprintf("| `%s` | %.3f | %.3f | %.3f | %.3f | %.3f | %.3f | %d |",
				arm, m.TPR_Watch, m.FPR_Watch, m.F1_Watch, m.TPR_Alert, m.FPR_Alert, m.F1_Alert, m.Traces)
			fmt.Println(line)
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, []byte(b.String()), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("\nWrote %s\n", *outPath)
}
