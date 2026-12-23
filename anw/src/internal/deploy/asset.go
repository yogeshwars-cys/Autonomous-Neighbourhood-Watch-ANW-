package deploy

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"anw/internal/agent"
)

// Asset is a service the network looks after. Every node lists the same
// assets, so they agree on capability bits; only nodes able to repair one
// carry a Repair command. Commands come from the local file only: the
// network can ask for "restart web", never say how.
type Asset struct {
	ID     string   `json:"id"`
	Probe  string   `json:"probe"`
	Repair []string `json:"repair,omitempty"`
}

// Phase is where an asset is in its life.
type Phase string

const (
	Unknown   Phase = "unknown"
	Healthy   Phase = "healthy"
	Degraded  Phase = "degraded" // answering, but unusually slowly
	Down      Phase = "down"
	Repairing Phase = "repairing"
)

const (
	downAfter       = 3           // failed probes in a row before an asset is down
	incidentWindow  = time.Minute // spacing between attempts on one asset
	authorizeWithin = 10 * time.Second
	maxRepairsHour  = 3
	repairTimeout   = 30 * time.Second
	recoverDeadline = 20 * time.Second

	capAssets agent.Capability = 1 << 8 // first of the per-asset bits
	maxAssets                  = 20
)

// AssetStatus is the public view of one asset.
type AssetStatus struct {
	ID      string `json:"id"`
	Phase   Phase  `json:"phase"`
	Latency string `json:"latency,omitempty"`
	Error   string `json:"error,omitempty"`
	Repairs int    `json:"repairs_here"`
}

// Keeper watches assets for one node and does its share of the repairs.
// It implements agent.TaskExecutor.
type Keeper struct {
	// AllowRepair must be set for commands to run. Without it a repair
	// step reports what it would have done and fails, which stops the
	// plan before anything claims to be fixed.
	AllowRepair bool

	// Every is how often probes run, Timeout how long one may take.
	Every, Timeout time.Duration

	agent   *agent.Agent
	since   map[string]time.Time // when this node first saw an asset down
	waiting map[string]time.Time // tasks not yet known to be authorised
	ctx     context.Context
	assets  []Asset
	watch   map[string]*Watch
	repairs map[string][]time.Time

	mu      sync.Mutex
	running map[string]*outcome
}

type outcome struct {
	done   bool
	state  agent.TaskState
	result string
}

// NewKeeper validates the asset list and starts watching it.
func NewKeeper(ctx context.Context, assets []Asset, every, timeout time.Duration) (*Keeper, error) {
	if len(assets) > maxAssets {
		return nil, fmt.Errorf("%d assets, at most %d are supported", len(assets), maxAssets)
	}
	k := &Keeper{since: map[string]time.Time{}, waiting: map[string]time.Time{}, ctx: ctx, Every: every, Timeout: timeout, watch: map[string]*Watch{}, repairs: map[string][]time.Time{}, running: map[string]*outcome{}}
	k.assets = append(k.assets, assets...)
	sort.Slice(k.assets, func(i, j int) bool { return k.assets[i].ID < k.assets[j].ID })
	for _, a := range k.assets {
		if a.ID == "" || a.Probe == "" || strings.ContainsAny(a.ID, "/ ") {
			return nil, fmt.Errorf("asset %q needs an id without spaces or slashes, and a probe", a.ID)
		}
		if k.watch[a.ID] != nil {
			return nil, fmt.Errorf("asset %q is listed twice", a.ID)
		}
		w := &Watch{Target: a.Probe, Norm: Normalizer{Need: 20, Floor: 0.5}}
		k.watch[a.ID] = w
		go w.Run(ctx, every, timeout)
	}
	return k, nil
}

func (k *Keeper) bit(id string) agent.Capability {
	for i, a := range k.assets {
		if a.ID == id {
			return capAssets << i
		}
	}
	return 0
}

// Caps is what this node can do: probe anything, repair what it has
// commands for.
func (k *Keeper) Caps() agent.Capability {
	c := agent.CapProbe
	for _, a := range k.assets {
		if len(a.Repair) > 0 {
			c |= k.bit(a.ID)
		}
	}
	return c
}

// Read makes the keeper a sensor: the reading of its worst asset.
func (k *Keeper) Read() float64 {
	worst := ordinary
	for _, a := range k.assets {
		if v := k.watch[a.ID].Read(); v > worst {
			worst = v
		}
	}
	return worst
}

// Attach makes this keeper the one that carries out a's tasks and judges
// its joint plans. WithTasks and WithCouncil must have been called.
func (k *Keeper) Attach(a *agent.Agent) {
	k.agent = a
	a.Board.Executor = k
	a.Council.Endorse = k.endorse
}

func (k *Keeper) down(id string) bool {
	w := k.watch[id]
	if w == nil {
		return false
	}
	_, fails, _, _ := w.State()
	return fails >= downAfter
}

func incidentPrefix(id string) string { return "asset/" + id + "/" }

func (k *Keeper) plan(id string) []agent.PlanStep {
	t := agent.EntityID(id)
	return []agent.PlanStep{
		{Kind: "confirm-down", Target: t, Needs: agent.CapProbe, Work: 1},
		{Kind: "repair", Target: t, Needs: k.bit(id), Work: 5, After: []string{"confirm-down:" + id}, Resource: id},
		{Kind: "confirm-up", Target: t, Needs: agent.CapProbe, Work: 2, After: []string{"repair:" + id}},
	}
}

// endorse votes only for the standard plan, on an asset this node can see
// is down.
func (k *Keeper) endorse(key string, steps []agent.PlanStep) bool {
	for _, a := range k.assets {
		if !strings.HasPrefix(key, incidentPrefix(a.ID)) {
			continue
		}
		want := map[string]agent.PlanStep{}
		for _, s := range k.plan(a.ID) {
			want[s.ID()] = s
		}
		if len(steps) != len(want) {
			return false
		}
		for _, s := range steps {
			w, ok := want[s.ID()]
			if !ok || w.Needs != s.Needs || w.Resource != s.Resource || strings.Join(w.After, ",") != strings.Join(s.After, ",") {
				return false
			}
		}
		return k.down(a.ID)
	}
	return false
}

// Incidents proposes a joint repair plan for every asset this node sees
// down. A majority must see the outage for themselves before the plan is
// agreed, it is confirmed again before anything is restarted, and the
// service must answer before the plan counts as done.
//
// The leader proposes first and the others hold back, so one outage gets
// one plan. Without a leader they propose anyway, a little later.
func (k *Keeper) Incidents(now time.Time) {
	stages := k.agent.PlanStages()
	for _, a := range k.assets {
		if !k.down(a.ID) {
			delete(k.since, a.ID)
			continue
		}
		at, ok := k.since[a.ID]
		if !ok {
			at = now
			k.since[a.ID] = now
		}
		if l := k.agent.Leader(); l != k.agent.State.ID && now.Sub(at) < 6*k.agent.HeartbeatInterval {
			continue
		}
		key := incidentPrefix(a.ID) + strconv.FormatInt(now.Unix()/int64(incidentWindow/time.Second), 10)
		open := false
		for other, stage := range stages {
			if strings.HasPrefix(other, incidentPrefix(a.ID)) && (stage == agent.PlanVoting || stage == agent.PlanRunning) {
				open = true
			}
		}
		if _, tried := stages[key]; !open && !tried {
			k.agent.Council.Propose(key, k.plan(a.ID), now)
		}
	}
}

// refusal says why a task must not be carried out, or "" if it may. wait
// means the answer may still change.
func (k *Keeper) refusal(t agent.Task, now time.Time) (why string, wait bool) {
	if !k.agent.Council.Authorizes(t) {
		at, ok := k.waiting[t.ID]
		if !ok {
			at = now
			k.waiting[t.ID] = now
		}
		return "not part of an agreed plan", now.Sub(at) < authorizeWithin
	}
	if t.Kind == "repair" {
		for _, r := range k.agent.Board.Records() {
			if r.Kind == "repair" && r.Subject == t.Subject && r.ID < t.ID && r.State == agent.TaskClaimed {
				return "another plan is already repairing it", false
			}
		}
	}
	return "", false
}

// Poll implements agent.TaskExecutor. Work runs in the background and is
// reported when it ends.
func (k *Keeper) Poll(t agent.Task, now time.Time) (agent.TaskState, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	o, ok := k.running[t.ID]
	if !ok {
		if why, wait := k.refusal(t, now); wait {
			return agent.TaskClaimed, ""
		} else if why != "" {
			delete(k.waiting, t.ID)
			return agent.TaskFailed, why
		}
		delete(k.waiting, t.ID)
		o = &outcome{}
		k.running[t.ID] = o
		go k.do(t, o)
	}
	if !o.done {
		return agent.TaskClaimed, ""
	}
	delete(k.running, t.ID)
	return o.state, o.result
}

func (k *Keeper) do(t agent.Task, o *outcome) {
	state, result := k.carryOut(t)
	log.Printf("task %s: %s (%s)", t.ID, state, result)
	k.mu.Lock()
	o.done, o.state, o.result = true, state, result
	k.mu.Unlock()
}

func (k *Keeper) carryOut(t agent.Task) (agent.TaskState, string) {
	var asset *Asset
	for i := range k.assets {
		if k.assets[i].ID == string(t.Subject) {
			asset = &k.assets[i]
		}
	}
	if asset == nil {
		return agent.TaskFailed, "unknown asset"
	}
	probe := func() error {
		ctx, cancel := context.WithTimeout(k.ctx, k.Timeout)
		defer cancel()
		_, err := Probe(ctx, asset.Probe)
		return err
	}
	switch t.Kind {
	case "confirm-down":
		// A fresh look, spaced out: one lost packet is not an outage.
		for i := 0; i < downAfter; i++ {
			if probe() == nil {
				return agent.TaskFailed, "it is answering"
			}
			if !k.sleep(k.Every) {
				return agent.TaskFailed, "shutting down"
			}
		}
		return agent.TaskDone, "confirmed down"
	case "repair":
		return k.repair(asset, probe)
	case "confirm-up":
		for end := time.Now().Add(recoverDeadline); time.Now().Before(end); {
			if probe() == nil {
				return agent.TaskDone, "answering again"
			}
			if !k.sleep(k.Every) {
				break
			}
		}
		return agent.TaskFailed, "still not answering"
	}
	return agent.TaskFailed, "unknown kind of work: " + t.Kind
}

func (k *Keeper) sleep(d time.Duration) bool {
	select {
	case <-k.ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (k *Keeper) repair(a *Asset, probe func() error) (agent.TaskState, string) {
	if len(a.Repair) == 0 {
		return agent.TaskFailed, "no repair command on this node"
	}
	if probe() == nil {
		return agent.TaskDone, "already answering, nothing to do"
	}
	if !k.AllowRepair {
		return agent.TaskFailed, "dry run, would have run: " + strings.Join(a.Repair, " ")
	}
	now := time.Now()
	k.mu.Lock()
	recent := k.repairs[a.ID][:0:0]
	for _, t := range k.repairs[a.ID] {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	allowed := len(recent) < maxRepairsHour
	if allowed {
		recent = append(recent, now)
	}
	k.repairs[a.ID] = recent
	k.mu.Unlock()
	if !allowed {
		return agent.TaskFailed, fmt.Sprintf("%d repairs in the last hour did not hold, leaving it to a person", maxRepairsHour)
	}
	ctx, cancel := context.WithTimeout(k.ctx, repairTimeout)
	defer cancel()
	if err := exec.CommandContext(ctx, a.Repair[0], a.Repair[1:]...).Run(); err != nil {
		return agent.TaskFailed, "repair command: " + err.Error()
	}
	return agent.TaskDone, "repair command succeeded"
}

// Status reports every asset.
func (k *Keeper) Status() []AssetStatus {
	k.mu.Lock()
	defer k.mu.Unlock()
	busy := map[string]bool{}
	for id := range k.running {
		if i := strings.LastIndex(id, "/repair:"); i >= 0 {
			busy[id[i+len("/repair:"):]] = true
		}
	}
	var out []AssetStatus
	for _, a := range k.assets {
		w := k.watch[a.ID]
		lat, fails, probes, err := w.State()
		s := AssetStatus{ID: a.ID, Phase: Healthy, Repairs: len(k.repairs[a.ID])}
		switch {
		case probes == 0:
			s.Phase = Unknown
		case busy[a.ID]:
			s.Phase = Repairing
		case fails >= downAfter:
			s.Phase = Down
		case fails > 0:
			s.Phase = Degraded
		}
		if err != nil {
			s.Error = err.Error()
		} else if probes > 0 {
			s.Latency = lat.Round(100 * time.Microsecond).String()
		}
		out = append(out, s)
	}
	return out
}
