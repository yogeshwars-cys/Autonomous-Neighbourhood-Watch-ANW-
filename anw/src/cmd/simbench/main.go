// Command simbench measures ANW in virtual time. Every (scenario, arm,
// seed) is one deterministic simulation in its own process, because the
// agent package's clock is process-wide.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type metrics map[string]float64

type job struct {
	Scenario string
	Arm      string
	Seed     int64
}

type result struct {
	job
	M metrics
}

// suite is a family of scenarios that share arms.
type suite struct {
	scenarios []string
	arms      []string
	run       func(j job) metrics
}

var suites = map[string]suite{
	"core":    {[]string{"calm", "cluster", "liar", "liveness", "noisy", "partition"}, []string{"m5", "m11"}, runCore},
	"cyber":   {[]string{"unsw_burst", "unsw_interleaved", "nsl_burst"}, []string{"m5", "m7", "m10sh", "m11"}, runCyber},
	"tasks":   {[]string{"steady", "crash", "partition"}, []string{"self", "random", "board"}, runTasks},
	"duty":    {[]string{"n08", "n16", "n24", "n32"}, []string{"m11", "roster"}, runDuty},
	"plans":   {[]string{"loss00", "loss20", "loss40", "partition"}, []string{"solo", "council"}, runPlans},
	"lessons": {[]string{"synthetic", "nsl", "unsw"}, []string{"none", "own", "shared"}, runLessons},
	"org":     {[]string{"loss00", "loss20", "crash", "burst"}, []string{"sentinels4", "workers", "adaptive"}, runOrg},
	"attack":  {[]string{"none", "impersonate", "replay", "sybil_alarm", "sybil_calm", "hoard"}, []string{"open", "guard", "roster"}, runAttack},
}

func main() {
	log.SetOutput(io.Discard)
	name := flag.String("suite", "core", "suite to run")
	only := flag.String("scenarios", "", "comma-separated subset of scenarios")
	arms := flag.String("arms", "", "comma-separated subset of arms")
	seeds := flag.Int("seeds", 10, "seeds per scenario and arm")
	par := flag.Int("parallel", 8, "worker processes")
	out := flag.String("out", "", "directory for summary.md and raw.jsonl")
	worker := flag.Bool("worker", false, "internal: read jobs on stdin, write results on stdout")
	flag.Parse()

	s, ok := suites[*name]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown suite %q\n", *name)
		os.Exit(2)
	}
	if *worker {
		in := bufio.NewScanner(os.Stdin)
		enc := json.NewEncoder(os.Stdout)
		for in.Scan() {
			var j job
			if json.Unmarshal(in.Bytes(), &j) == nil {
				enc.Encode(result{j, s.run(j)})
			}
		}
		return
	}
	if *only != "" {
		s.scenarios = strings.Split(*only, ",")
	}
	if *arms != "" {
		s.arms = strings.Split(*arms, ",")
	}
	var jobs []job
	for seed := 1; seed <= *seeds; seed++ {
		for _, sc := range s.scenarios {
			for _, a := range s.arms {
				jobs = append(jobs, job{sc, a, int64(seed)})
			}
		}
	}
	t0 := time.Now()
	results := dispatch(*name, jobs, *par)
	md := render(*name, s, *seeds, results)
	fmt.Print(md)
	fmt.Printf("\n%d simulations in %s\n", len(jobs), time.Since(t0).Round(time.Millisecond))
	if *out != "" {
		if err := write(*out, md, results); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func dispatch(name string, jobs []job, par int) []result {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ch := make(chan job)
	var mu sync.Mutex
	var out []result
	var wg sync.WaitGroup
	for w := 0; w < par; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(exe, "-worker", "-suite", name)
			cmd.Stderr = os.Stderr
			in, _ := cmd.StdinPipe()
			rd, _ := cmd.StdoutPipe()
			if err := cmd.Start(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			enc, dec := json.NewEncoder(in), json.NewDecoder(rd)
			for j := range ch {
				var r result
				if err := enc.Encode(j); err != nil {
					fmt.Fprintf(os.Stderr, "%+v: %v\n", j, err)
					os.Exit(1)
				}
				if err := dec.Decode(&r); err != nil {
					fmt.Fprintf(os.Stderr, "%+v: worker died: %v\n", j, err)
					os.Exit(1)
				}
				mu.Lock()
				out = append(out, r)
				mu.Unlock()
			}
			in.Close()
			cmd.Wait()
		}()
	}
	for _, j := range jobs {
		ch <- j
	}
	close(ch)
	wg.Wait()
	return out
}

func meanSD(v []float64) (float64, float64) {
	var m, ss float64
	for _, x := range v {
		m += x
	}
	m /= float64(len(v))
	for _, x := range v {
		ss += (x - m) * (x - m)
	}
	if len(v) < 2 {
		return m, 0
	}
	return m, math.Sqrt(ss / float64(len(v)-1))
}

func render(name string, s suite, seeds int, rs []result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# simbench: %s\n\nVirtual-time simulation of the production agents, %d seeds, mean ± sample SD. `n` is shown when a metric was undefined for some seeds.\n", name, seeds)
	for _, sc := range s.scenarios {
		vals := map[string]map[string][]float64{}
		for _, r := range rs {
			if r.Scenario != sc {
				continue
			}
			for k, v := range r.M {
				if vals[k] == nil {
					vals[k] = map[string][]float64{}
				}
				vals[k][r.Arm] = append(vals[k][r.Arm], v)
			}
		}
		keys := make([]string, 0, len(vals))
		for k := range vals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintf(&b, "\n## %s\n\n| metric | %s |\n|---|%s\n", sc, strings.Join(s.arms, " | "), strings.Repeat("---|", len(s.arms)))
		for _, k := range keys {
			fmt.Fprintf(&b, "| `%s` |", k)
			for _, a := range s.arms {
				v := vals[k][a]
				if len(v) == 0 {
					b.WriteString(" — |")
					continue
				}
				m, sd := meanSD(v)
				fmt.Fprintf(&b, " %.3f ± %.3f", m, sd)
				if len(v) < seeds {
					fmt.Fprintf(&b, " (n=%d)", len(v))
				}
				b.WriteString(" |")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func write(dir, md string, rs []result) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(md), 0o644); err != nil {
		return err
	}
	sort.Slice(rs, func(i, j int) bool {
		a, b := rs[i], rs[j]
		if a.Scenario != b.Scenario {
			return a.Scenario < b.Scenario
		}
		if a.Arm != b.Arm {
			return a.Arm < b.Arm
		}
		return a.Seed < b.Seed
	})
	f, err := os.Create(filepath.Join(dir, "raw.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range rs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}
