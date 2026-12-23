package deploy

import (
	"context"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"anw/internal/agent"
)

func TestHostMetricsAreReal(t *testing.T) {
	for _, m := range []string{"cpu", "mem", "disk:."} {
		h := &HostSensor{Metric: m}
		h.Sample()
		time.Sleep(50 * time.Millisecond)
		v, err := h.Sample()
		if err != nil || v < 0 || v > 100 || (m != "cpu" && v == 0) {
			t.Errorf("%s = %.1f, %v", m, v, err)
		}
	}
	if v := (&HostSensor{Metric: "nonsense"}).Read(); v != failed {
		t.Errorf("an unreadable metric reads %.0f, want the failure reading", v)
	}
}

func TestNormalizerFlagsOnlyUnusualReadings(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	n := Normalizer{Need: 60, Floor: 0.05}
	alarms := 0
	for i := 0; i < 2000; i++ {
		if n.Scale(40+2*r.NormFloat64()) > ordinary*1.4 {
			alarms++
		}
	}
	if alarms > 10 {
		t.Errorf("%d alarms in 2000 ordinary readings", alarms)
	}
	if v := n.Scale(95); v < ordinary*2 {
		t.Errorf("95 against a usual 40 reads only %.1f", v)
	}
}

func TestForecast(t *testing.T) {
	t0 := time.Unix(1e6, 0)
	run := func(seed int64, slope float64) (time.Duration, bool) {
		r := rand.New(rand.NewSource(seed))
		f := Forecast{Limit: 90}
		for i := 0; i < 100; i++ {
			v := 50 + slope*float64(i) + r.NormFloat64()
			if r.Float64() < 0.05 {
				v += 30 // outliers
			}
			f.Add(t0.Add(time.Duration(i)*time.Minute), v)
		}
		return f.Until()
	}
	falseTrend, missed := 0, 0
	for s := int64(0); s < 300; s++ {
		if _, ok := run(s, 0); ok {
			falseTrend++
		}
		// 0.1 a minute from 50: 90 is 400 minutes from the start, 300 from now
		if left, ok := run(s, 0.1); !ok || left < 200*time.Minute || left > 450*time.Minute {
			missed++
		}
	}
	if falseTrend > 3 || missed > 15 {
		t.Errorf("%d false trends and %d bad forecasts in 300", falseTrend, missed)
	}
	if _, ok := run(1, -0.1); ok {
		t.Error("a falling metric was forecast to hit its limit")
	}
}

func TestProbe(t *testing.T) {
	code := http.StatusOK
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	addr := strings.TrimPrefix(s.URL, "http://")
	ctx := context.Background()
	for _, target := range []string{s.URL, "tcp://" + addr} {
		if _, err := Probe(ctx, target); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
	code = 503
	if _, err := Probe(ctx, s.URL); err == nil {
		t.Error("a 503 passed as healthy")
	}
	s.Close()
	if _, err := Probe(ctx, "tcp://"+addr); err == nil {
		t.Error("a closed port passed as healthy")
	}
}

func TestConfigRefusesUnsafeSettings(t *testing.T) {
	dir := t.TempDir()
	base := `"id":"a","listen":"127.0.0.1:0","key_file":"k","state_file":"s","host":["cpu"]`
	for name, extra := range map[string]string{
		"commands without a roster": `,"allow_commands":true`,
		"public status page":        `,"status":"0.0.0.0:9100"`,
		"roster without this node":  `,"roster":{"b":"00"}`,
		"misspelt field":            `,"asets":[]`,
	} {
		p := filepath.Join(dir, "c.json")
		os.WriteFile(p, []byte("{"+base+extra+"}"), 0o600)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("accepted: %s", name)
		}
	}
	p := filepath.Join(dir, "c.json")
	os.WriteFile(p, []byte("{"+base+"}"), 0o600)
	if _, err := LoadConfig(p); err != nil {
		t.Error(err)
	}
}

// service is a fake web server a repair "command" can bring back.
type service struct {
	addr string
	up   atomic.Bool
}

func startService(t *testing.T) *service {
	s := &service{}
	s.up.Store(true)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.addr = l.Addr().String()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/restart" {
			s.up.Store(true)
		}
		if !s.up.Load() {
			w.WriteHeader(500)
		}
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return s
}

func freeUDP(t *testing.T) string {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().String()
}

// startNodes runs real nodes over real loopback UDP. Only node 1 has a
// repair command.
func startNodes(t *testing.T, count int, svc *service, repair []string, allow bool) ([]*Node, func()) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	roster, addrs := map[string]string{}, []string{}
	for i := 0; i < count; i++ {
		id, err := agent.LoadIdentity(filepath.Join(dir, fmt.Sprintf("n%d.key", i)))
		if err != nil {
			t.Fatal(err)
		}
		roster[fmt.Sprintf("n%d", i)] = fmt.Sprintf("%x", []byte(id.Public))
		addrs = append(addrs, freeUDP(t))
	}
	var nodes []*Node
	done := make(chan error, count)
	for i := 0; i < count; i++ {
		as := Asset{ID: "web", Probe: "http://" + svc.addr + "/"}
		if i == 1 {
			as.Repair = repair
		}
		n, err := NewNode(ctx, Config{
			ID: fmt.Sprintf("n%d", i), Listen: addrs[i], Peers: addrs[:1], Roster: roster,
			KeyFile: filepath.Join(dir, fmt.Sprintf("n%d.key", i)), StateFile: filepath.Join(dir, fmt.Sprintf("n%d.json", i)),
			Tick: Duration(50 * time.Millisecond), Heartbeat: Duration(100 * time.Millisecond),
			ProbeEvery: Duration(100 * time.Millisecond), ProbeTimeout: Duration(500 * time.Millisecond),
			Assets: []Asset{as}, AllowCommands: allow,
		})
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, n)
		go func() { done <- n.Run(ctx) }()
	}
	return nodes, func() {
		cancel()
		for range nodes {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
}

func waitFor(d time.Duration, ok func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

func plansIn(n *Node, stage string) (k int) {
	if s := n.status.Load(); s != nil {
		for _, v := range s.Plans {
			if v == stage {
				k++
			}
		}
	}
	return
}

// The test binary stands in for the repair command.
func TestMain(m *testing.M) {
	if u := os.Getenv("ANW_TEST_RESTART"); u != "" && len(os.Args) > 1 && os.Args[1] == "restart" {
		if r, err := http.Get(u); err != nil || r.StatusCode != 200 {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestNodesAgreeOnAndRepairAnOutage(t *testing.T) {
	svc := startService(t)
	t.Setenv("ANW_TEST_RESTART", "http://"+svc.addr+"/restart")
	nodes, stop := startNodes(t, 4, svc, []string{os.Args[0], "restart"}, true)
	defer stop()
	ready := waitFor(10*time.Second, func() bool {
		for _, n := range nodes {
			if s := n.status.Load(); s == nil || len(s.Members) != 4 || s.Leader == "" || s.Assets[0].Phase != Healthy {
				return false
			}
		}
		return true
	})
	if !ready {
		t.Fatalf("nodes did not form a community: %+v", nodes[0].status.Load())
	}
	svc.up.Store(false)
	if !waitFor(20*time.Second, func() bool { return svc.up.Load() && plansIn(nodes[3], "done") == 1 }) {
		t.Fatalf("not repaired: up=%v status=%+v", svc.up.Load(), nodes[3].status.Load())
	}
	repairs := 0
	for _, n := range nodes {
		for _, a := range n.status.Load().Assets {
			repairs += a.Repairs
		}
	}
	if repairs != 1 {
		t.Errorf("the repair ran %d times, want once", repairs)
	}
}

func TestDryRunNeverRunsCommands(t *testing.T) {
	svc := startService(t)
	t.Setenv("ANW_TEST_RESTART", "http://"+svc.addr+"/restart")
	nodes, stop := startNodes(t, 3, svc, []string{os.Args[0], "restart"}, false)
	defer stop()
	waitFor(10*time.Second, func() bool { s := nodes[0].status.Load(); return s != nil && len(s.Members) == 3 })
	svc.up.Store(false)
	if !waitFor(15*time.Second, func() bool { return plansIn(nodes[0], "failed") == 1 }) {
		t.Errorf("the plan should stop at the dry-run step: %+v", nodes[0].status.Load())
	}
	if svc.up.Load() {
		t.Error("a dry run changed the service")
	}
}

func TestStatusPageAnswersOnlyLoopbackHosts(t *testing.T) {
	n := &Node{}
	n.status.Store(&Status{ID: "a"})
	for host, want := range map[string]int{"127.0.0.1:9100": 200, "localhost:9100": 200, "evil.example": 403} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		w := httptest.NewRecorder()
		n.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %s: %d, want %d", host, w.Code, want)
		}
	}
}

// Load differs between honest machines, so it must not reach peers as if it
// were a claim about something they can check.
func TestHostLoadIsNotSharedWhenThereAreAssets(t *testing.T) {
	busy := &HostSensor{Metric: "nonsense"} // reads as failed, the most extreme value
	k := &Keeper{assets: []Asset{{ID: "web"}}, watch: map[string]*Watch{"web": {}}}
	n := &Node{host: []*HostSensor{busy}, Keeper: k}
	if v := n.read(); v != ordinary || !busy.odd {
		t.Errorf("shared reading %.0f, flagged locally %v; want %.0f and true", v, busy.odd, ordinary)
	}
	n.Keeper = &Keeper{}
	if v := n.read(); v != failed {
		t.Errorf("with nothing else to sense, host load should be used: %.0f", v)
	}
}
