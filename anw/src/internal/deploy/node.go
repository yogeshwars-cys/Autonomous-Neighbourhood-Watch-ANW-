package deploy

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"time"

	"anw/internal/agent"
)

// Duration is a time.Duration written as "10s" in JSON.
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("durations are written like \"10s\": %w", err)
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

// Upkeep watches a host metric's trend and acts before it reaches Limit.
type Upkeep struct {
	Metric  string   `json:"metric"`
	Limit   float64  `json:"limit"`             // percent in use
	Within  Duration `json:"within"`            // warn when the limit is this close
	Command []string `json:"command,omitempty"` // local clean-up, at most once a day
}

// Config describes one node.
type Config struct {
	ID        string            `json:"id"`
	Listen    string            `json:"listen"`
	Peers     []string          `json:"peers"`
	KeyFile   string            `json:"key_file"`
	StateFile string            `json:"state_file"`
	Roster    map[string]string `json:"roster"` // node ID -> public key in hex, this node included
	Tick      Duration          `json:"tick"`
	Heartbeat Duration          `json:"heartbeat"`

	Host   []string `json:"host"` // "cpu", "mem", "disk:<path>"
	Assets []Asset  `json:"assets"`
	Upkeep []Upkeep `json:"upkeep"`

	ProbeEvery   Duration `json:"probe_every"`
	ProbeTimeout Duration `json:"probe_timeout"`

	// AllowCommands lets this node run the repair and upkeep commands in
	// this file. Off, it only reports what it would have run.
	AllowCommands bool `json:"allow_commands"`

	// Status is a loopback address for the read-only status page.
	Status string `json:"status"`
}

// LoadConfig reads and checks a config file. Relative paths in it are
// relative to the file.
func LoadConfig(path string) (Config, error) {
	c := Config{Tick: Duration(500 * time.Millisecond), Heartbeat: Duration(time.Second), ProbeEvery: Duration(2 * time.Second), ProbeTimeout: Duration(2 * time.Second)}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	for _, p := range []*string{&c.KeyFile, &c.StateFile} {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(filepath.Dir(path), *p)
		}
	}
	return c, c.check()
}

func (c Config) check() error {
	switch {
	case c.ID == "" || c.Listen == "" || c.KeyFile == "" || c.StateFile == "":
		return errors.New("id, listen, key_file and state_file are required")
	case c.Tick <= 0 || c.Heartbeat <= 0 || c.ProbeEvery <= 0 || c.ProbeTimeout <= 0:
		return errors.New("intervals must be positive")
	case len(c.Host) == 0 && len(c.Assets) == 0:
		return errors.New("nothing to watch: list host metrics or assets")
	}
	if len(c.Roster) > 0 && c.Roster[c.ID] == "" {
		return fmt.Errorf("the roster does not list this node (%s)", c.ID)
	}
	if c.AllowCommands && len(c.Roster) == 0 {
		return errors.New("allow_commands needs a roster: without one, strangers could vote on what this machine runs")
	}
	for _, u := range c.Upkeep {
		if u.Metric == "" || u.Limit <= 0 || u.Within <= 0 {
			return errors.New("upkeep needs metric, limit and within")
		}
	}
	if c.Status != "" {
		host, _, err := net.SplitHostPort(c.Status)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("status address %q must be a loopback address such as 127.0.0.1:9100", c.Status)
		}
	}
	return nil
}

func (c Config) roster() (map[string]ed25519.PublicKey, error) {
	if len(c.Roster) == 0 {
		return nil, nil
	}
	out := map[string]ed25519.PublicKey{}
	for id, s := range c.Roster {
		k, err := hex.DecodeString(s)
		if err != nil || len(k) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("roster key for %s is not a 32-byte hex key", id)
		}
		out[id] = k
	}
	return out, nil
}

// saved is the state file.
type saved struct {
	ID    string         `json:"id"`
	Agent agent.Snapshot `json:"agent"`
}

// Node is one deployed agent.
type Node struct {
	Agent  *agent.Agent
	Keeper *Keeper

	cfg    Config
	host   []*HostSensor
	upkeep []*upkeepState
	status atomic.Pointer[Status]
	ticks  int
}

type upkeepState struct {
	Upkeep
	sensor *HostSensor
	trend  Forecast
	nextAt time.Time
	lastDo time.Time
	left   time.Duration
	due    bool
}

// Status is what the status page shows.
type Status struct {
	Time      time.Time          `json:"time"`
	ID        string             `json:"id"`
	State     string             `json:"state"`
	Danger    float64            `json:"danger"`
	Host      map[string]float64 `json:"host,omitempty"`
	Unusual   []string           `json:"host_unusual,omitempty"`
	Community string             `json:"community"`
	Leader    string             `json:"leader"`
	Role      string             `json:"role"`
	Members   []string           `json:"members"`
	Assets    []AssetStatus      `json:"assets,omitempty"`
	Plans     map[string]string  `json:"plans,omitempty"`
	Forecasts map[string]string  `json:"forecasts,omitempty"`
	Refused   map[string]int     `json:"refused,omitempty"`
	Commands  bool               `json:"commands_allowed"`
}

type sensorFunc func() float64

func (f sensorFunc) Read() float64 { return f() }

// NewNode builds a node from its config. ctx bounds its background work.
func NewNode(ctx context.Context, c Config) (*Node, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	roster, err := c.roster()
	if err != nil {
		return nil, err
	}
	id, err := agent.LoadIdentity(c.KeyFile)
	if err != nil {
		return nil, err
	}
	if roster != nil && !roster[c.ID].Equal(id.Public) {
		return nil, fmt.Errorf("the roster's key for %s does not match %s (this key is %x)", c.ID, c.KeyFile, []byte(id.Public))
	}
	n := &Node{cfg: c}
	for _, m := range c.Host {
		h := &HostSensor{Metric: m, Norm: Normalizer{Need: 60, Floor: 0.1}}
		if _, err := h.Sample(); err != nil {
			return nil, fmt.Errorf("host metric %s: %w", m, err)
		}
		n.host = append(n.host, h)
	}
	for _, u := range c.Upkeep {
		s := &HostSensor{Metric: u.Metric}
		if _, err := s.Sample(); err != nil {
			return nil, fmt.Errorf("upkeep metric %s: %w", u.Metric, err)
		}
		n.upkeep = append(n.upkeep, &upkeepState{Upkeep: u, sensor: s, trend: Forecast{Limit: u.Limit}})
	}
	if n.Keeper, err = NewKeeper(ctx, c.Assets, time.Duration(c.ProbeEvery), time.Duration(c.ProbeTimeout)); err != nil {
		return nil, err
	}
	n.Keeper.AllowRepair = c.AllowCommands

	comm, err := agent.NewUDPCommunicator(c.Listen)
	if err != nil {
		return nil, err
	}
	a := agent.New(c.ID, sensorFunc(n.read), time.Duration(c.Tick))
	a.WithNetwork(comm, c.Peers, time.Duration(c.Heartbeat))
	a.WithEvents().WithWorldModel().WithSelfHealing().WithPlanner().WithReflection().WithLessons(true)
	a.WithTasks(n.Keeper.Caps(), 1, nil).WithCouncil(len(roster)).WithOrganization().WithGuard(id, roster)
	// Repairs are rare and always worth a hand; let every node take them.
	worker := agent.RoleWorker
	a.Org.FixedRole = &worker
	n.Agent = a
	n.Keeper.Attach(a)

	if raw, err := os.ReadFile(c.StateFile); err == nil {
		var s saved
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("%s is damaged (%w); move it away to start afresh", c.StateFile, err)
		}
		if s.ID != c.ID {
			return nil, fmt.Errorf("%s belongs to node %s", c.StateFile, s.ID)
		}
		a.Restore(s.Agent, time.Now())
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	a.Council.OnVote = func() {
		if err := n.save(); err != nil {
			// A vote that cannot be remembered must not be cast twice.
			log.Fatalf("cannot save state: %v", err)
		}
	}
	a.OnTick = n.tick
	return n, n.save()
}

// read is what the agent senses. Agents judge each other by whether their
// readings agree, so with assets configured they sense those, which every
// node can see. How busy one machine is says nothing about its neighbour:
// feeding that in made honest nodes distrust each other whenever their
// loads differed. Host metrics are then shown and logged by this node only.
func (n *Node) read() float64 {
	worst := ordinary
	for _, h := range n.host {
		v := h.Read()
		if odd := v >= hostUnusual; odd != h.odd {
			h.odd = odd
			raw, _ := h.last()
			log.Printf("host: %s is %s (%.1f%%)", h.Metric, map[bool]string{true: "unusual", false: "back to normal"}[odd], raw)
		}
		worst = math.Max(worst, v)
	}
	if len(n.Keeper.assets) > 0 {
		return n.Keeper.Read()
	}
	return worst
}

// save replaces the state file in one step, so a crash leaves either the
// old one or the new one.
func (n *Node) save() error {
	raw, err := json.Marshal(saved{n.cfg.ID, n.Agent.Snapshot()})
	if err != nil {
		return err
	}
	tmp := n.cfg.StateFile + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Windows refuses to replace a file someone is reading; that passes.
	for try := 0; ; try++ {
		if err = os.Rename(tmp, n.cfg.StateFile); err == nil || try == 20 {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// tick runs in the agent's own loop after every observation.
func (n *Node) tick(a *agent.Agent, _ time.Time) {
	now := time.Now()
	n.Keeper.Incidents(now)
	n.maintain(now)
	n.publish(now)
	if n.ticks++; n.ticks%60 == 0 {
		if err := n.save(); err != nil {
			log.Printf("cannot save state: %v", err)
		}
	}
}

func (n *Node) maintain(now time.Time) {
	for _, u := range n.upkeep {
		if now.Before(u.nextAt) {
			continue
		}
		// Sample so that the readings kept span a useful part of the
		// horizon: a day's warning cannot be judged from one minute.
		every := time.Duration(u.Within) / 500
		if every < time.Second {
			every = time.Second
		}
		u.nextAt = now.Add(every)
		v, err := u.sensor.Sample()
		if err != nil {
			continue
		}
		u.trend.Add(now, v)
		left, ok := u.trend.Until()
		wasDue := u.due
		u.left, u.due = left, ok && left <= time.Duration(u.Within)
		if !u.due || wasDue && now.Sub(u.lastDo) < 24*time.Hour || now.Sub(u.lastDo) < 24*time.Hour {
			continue
		}
		u.lastDo = now
		log.Printf("upkeep: %s is at %.1f%% and will reach %.0f%% in about %s", u.Metric, v, u.Limit, left.Round(time.Second))
		switch {
		case len(u.Command) == 0:
		case !n.cfg.AllowCommands:
			log.Printf("upkeep: dry run, would have run %q", u.Command)
		default:
			cmd := append([]string(nil), u.Command...)
			go func() {
				ctx, cancel := context.WithTimeout(n.Keeper.ctx, 10*time.Minute)
				defer cancel()
				err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).Run()
				log.Printf("upkeep: ran %q: %v", cmd, err)
			}()
		}
	}
}

func (n *Node) publish(now time.Time) {
	a := n.Agent
	s := &Status{
		Time: now, ID: n.cfg.ID, State: a.State.Status.String(), Danger: a.State.DangerScore,
		Community: a.Community(), Leader: a.Leader(), Role: a.Role().String(), Members: a.Members(),
		Assets: n.Keeper.Status(), Host: map[string]float64{}, Plans: map[string]string{},
		Forecasts: map[string]string{}, Refused: map[string]int{}, Commands: n.cfg.AllowCommands,
	}
	for _, h := range n.host {
		raw, _ := h.last()
		s.Host[h.Metric] = math.Round(raw*10) / 10
		if h.odd {
			s.Unusual = append(s.Unusual, h.Metric)
		}
	}
	for k, v := range a.PlanStages() {
		s.Plans[k] = string(v)
	}
	for _, u := range n.upkeep {
		if u.due {
			s.Forecasts[u.Metric] = fmt.Sprintf("reaches %.0f%% in about %s", u.Limit, u.left.Round(time.Second))
		}
	}
	for k, v := range a.Guard.Rejected {
		s.Refused[k] = v
	}
	n.status.Store(s)
}

// Handler serves the read-only status as JSON.
func (n *Node) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		// A web page the operator visits must not be able to read this by
		// pointing its own domain at loopback.
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "unexpected host", http.StatusForbidden)
			return
		}
		s := n.status.Load()
		if r.Method != http.MethodGet || r.URL.Path != "/" || s == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		e.Encode(s)
	})
}

// Run runs the node until ctx ends, then saves its state.
func (n *Node) Run(ctx context.Context) error {
	if n.cfg.Status != "" {
		l, err := net.Listen("tcp", n.cfg.Status)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: n.Handler(), ReadHeaderTimeout: 5 * time.Second}
		go srv.Serve(l)
		defer srv.Close()
	}
	n.Agent.Run(ctx)
	return n.save()
}
