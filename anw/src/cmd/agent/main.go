// Command agent runs a single autonomous agent. With no networking
// flags, this is exactly the Milestone 1 agent. Pass -listen and -peers
// to also broadcast and receive heartbeats over real UDP — Milestone 2.
// Pass -events to additionally classify semantic events (Milestone 6).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"anw/internal/agent"
)

func main() {
	id := flag.String("id", "node-1", "agent identifier")
	tick := flag.Duration("tick", 500*time.Millisecond, "observation interval")
	spikeProb := flag.Float64("spike-prob", 0.05, "chance per tick of an injected anomaly")
	spikeMag := flag.Float64("spike-mag", 8.0, "size of an injected anomaly, against a sensor mean of 10 (large values are what make StatusAlert reachable at all)")
	seed := flag.Int64("seed", 0, "RNG seed for the synthetic sensor (0 = seed from the clock). Two runs given the same seed observe the identical sequence, which is what makes an A/B comparison between two runs meaningful")
	maxTicks := flag.Int("max-ticks", 0, "run for exactly this many ticks and then shut down (0 = run forever)")

	listen := flag.String("listen", "", "UDP address to listen on for peer heartbeats, e.g. :9001 (empty = networking disabled)")
	peers := flag.String("peers", "", "comma-separated SEED peer UDP addresses (just a bootstrap — more peers are discovered automatically via gossip), e.g. 127.0.0.1:9002")
	heartbeat := flag.Duration("heartbeat", time.Second, "how often to broadcast a heartbeat to known peers")

	adaptive := flag.Bool("adaptive", false, "Objective 7: enable volatility-driven adaptive watch/alert thresholds instead of fixed ones")
	pictureInterval := flag.Duration("picture-interval", 0, "Milestone 5 Extended: how often to log this agent's NetworkPicture (0 = disabled)")

	events := flag.Bool("events", false, "Milestone 6 / Objective 8: enable semantic event detection (Normal/Abnormal, Seen/Unseen classification)")
	eventLogPath := flag.String("event-log", "", "Milestone 6: file path to dump this agent's EventLog to as JSON on shutdown (empty = don't dump)")
	verboseEvents := flag.Bool("verbose-events", false, "Milestone 6: log a detailed FeatureVector-included line every tick an event is active, in addition to the concise Explain() summary")
	learningTicks := flag.Int("learning-ticks", 0, "Milestone 6: number of initial ticks during which unrecognized shapes are captured as baseline patterns instead of flagged as novel_pattern (0 = no learning phase)")
	memorySuppress := flag.Bool("memory-suppress", false, "Milestone 7: enable memory-influenced DangerScore suppression — familiar event patterns get a bounded discount (up to 40%)")
	world := flag.Bool("world", false, "Milestone 8 / Objective 10: maintain a local knowledge graph (reachability, trust, correlated segments) and log advisories with -picture-interval")
	reflect := flag.Bool("reflect", false, "Milestone 10 / Objective 12: enable reflection — judge past commitments, measure action efficacy, and report neighbourhood health (best with -plan)")
	plan := flag.Bool("plan", false, "Milestone 9 / Objective 11: enable planning — turn advisories into bounded, expiring, self-directed commitments (best with -world)")
	selfHeal := flag.Bool("selfheal", false, "Self-healing layer: tiered liveness, re-admission probation, and uncertainty-weighted influence")
	explain := flag.Bool("explain", false, "Milestone 11 / Objective 13: enable bitplane traces, decision tree logs, and autoimmunity peer audits")

	tasks := flag.Bool("tasks", false, "Milestone 12: share, claim and carry out tasks")
	council := flag.Int("council", 0, "Milestone 13: take part in joint plans; the value is the number of agents in the network (0 = off, implies -tasks)")
	lessons := flag.String("lessons", "", "Milestone 14: learn from past events, 'own' or 'shared' (empty = off)")
	org := flag.Bool("org", false, "Milestone 15: form communities, elect leaders, adapt roles (implies -tasks)")
	guard := flag.String("guard", "", "Milestone 16: sign and check heartbeats with the key in this file, created on first use (every agent needs it, or none)")

	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *maxTicks > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*maxTicks)*(*tick))
		defer cancel()
	}

	var sensor agent.Sensor
	if *seed != 0 {
		sensor = agent.NewSeededSyntheticSensor(10.0, 1.0, *spikeProb, *spikeMag, *seed)
	} else {
		sensor = agent.NewSyntheticSensor(10.0, 1.0, *spikeProb, *spikeMag)
	}
	a := agent.New(*id, sensor, *tick)

	if *adaptive {
		a.State.EnableAdaptiveThresholds()
		log.Printf("[%s] adaptive thresholds enabled", *id)
	}
	if *pictureInterval > 0 {
		a.PictureInterval = *pictureInterval
	}

	if *events {
		a.WithEvents()
		a.VerboseEvents = *verboseEvents
		if *learningTicks > 0 {
			a.WithLearningPhase(*learningTicks)
			log.Printf("[%s] learning phase: %d ticks", *id, *learningTicks)
		}
		log.Printf("[%s] semantic event detection enabled (verbose=%v)", *id, *verboseEvents)
	}
	if *memorySuppress {
		a.WithMemorySuppress()
		log.Printf("[%s] memory suppression enabled", *id)
	}
	if *eventLogPath != "" {
		a.EventLogPath = *eventLogPath
	}

	if *listen != "" {
		comm, err := agent.NewUDPCommunicator(*listen)
		if err != nil {
			log.Fatalf("failed to start networking on %s: %v", *listen, err)
		}

		var peerList []string
		if *peers != "" {
			peerList = strings.Split(*peers, ",")
		}

		a.WithNetwork(comm, peerList, *heartbeat)
		log.Printf("[%s] networking enabled: listening on %s, peers=%v", *id, *listen, peerList)
	}

	if *selfHeal {
		a.WithSelfHealing()
		log.Printf("[%s] self-healing layer enabled (tiered liveness, probation, uncertainty-weighted cooperation)", *id)
	}
	if *explain {
		a.WithExplainability()
		log.Printf("[%s] explainability enabled (Objective 13: bitplane trace slices, tree logs, autoimmunity audit)", *id)
	}

	// Milestone 8 is attached AFTER networking on purpose: the graph
	// itself works either way (see WithWorldModel), but warning about the
	// combination that produces an empty graph is worth more than the
	// symmetry of grouping this with the other opt-ins above.
	if *world {
		a.WithWorldModel()
		if *listen == "" {
			log.Printf("[%s] world model enabled, but networking is off — the graph will stay empty (pass -listen/-peers)", *id)
		} else {
			log.Printf("[%s] world model enabled (Objective 10: local knowledge graph)", *id)
		}
	}

	// Planning attaches after the world model for the same reason the
	// world model attaches after networking: the graph is the planner's
	// richest input, and warning about the degraded combination is
	// worth more than grouping the opt-ins together.
	if *reflect {
		a.WithReflection()
		if !*plan {
			log.Printf("[%s] reflection enabled without -plan — there will be no commitments to judge, but cluster health is still reported", *id)
		} else {
			log.Printf("[%s] reflection enabled (Objective 12: self-evaluation; changes NO behaviour by design)", *id)
		}
	}

	if *plan {
		a.WithPlanner()
		if !*world {
			log.Printf("[%s] planner enabled without -world — advisories will mostly read 'unknown', so planning will be limited to this agent's own state", *id)
		} else {
			log.Printf("[%s] planner enabled (Objective 11: goal generation, action selection, replanning)", *id)
		}
	}

	if *tasks || *council > 0 || *org {
		a.WithTasks(agent.CapProbe, 1, nil)
	}
	if *council > 0 {
		a.WithCouncil(*council)
	}
	switch *lessons {
	case "":
	case "own", "shared":
		a.WithLessons(*lessons == "shared")
	default:
		log.Fatalf("-lessons must be 'own' or 'shared', not %q", *lessons)
	}
	if *org {
		a.WithOrganization()
	}
	if *guard != "" {
		key, err := agent.LoadIdentity(*guard)
		if err != nil {
			log.Fatal(err)
		}
		a.WithGuard(key, nil)
	}

	a.Run(ctx)

	if a.EventLogPath != "" {
		dumpEventLog(*id, a.EventLogPath, a.State.EventLog)
	}
}

// dumpEventLog writes an agent's EventLog to disk as JSON on shutdown —
// the -event-log flag's implementation. A best-effort convenience for
// post-run inspection (e.g. by scripts/run-events-demo.sh), not part of
// the agent's own reasoning: a failure here is logged, never fatal.
func dumpEventLog(id, path string, log_ []agent.Event) {
	data, err := json.MarshalIndent(log_, "", "  ")
	if err != nil {
		log.Printf("[%s] could not marshal event log: %v", id, err)
		return
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Printf("[%s] could not write event log to %s: %v", id, path, err)
		return
	}
	log.Printf("[%s] wrote %d event(s) to %s", id, len(log_), path)
}
