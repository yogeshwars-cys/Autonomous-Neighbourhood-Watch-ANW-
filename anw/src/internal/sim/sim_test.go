package sim

import (
	"fmt"
	"io"
	"log"
	"os"
	"testing"
	"time"

	"anw/internal/agent"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

func fingerprint(seed int64) string {
	n := New(Config{Nodes: 6, Tick: 100 * time.Millisecond, Heartbeat: 200 * time.Millisecond, Latency: 5 * time.Millisecond, Loss: 0.05, Seed: seed},
		func(i int) agent.Sensor { return agent.NewSeededSyntheticSensor(10, 1, 0.05, 8, seed*100+int64(i)) },
		func(i int, a *agent.Agent) {
			a.State.EnableAdaptiveThresholds()
			a.WithEvents().WithMemorySuppress().WithWorldModel().WithPlanner().WithReflection().WithSelfHealing()
		})
	defer n.Close()
	n.Run(40 * time.Second)
	s := ""
	for _, a := range n.Agents {
		s += fmt.Sprintf("%s %.17g %.17g %v %d;", a.State.ID, a.State.DangerScore, a.State.CooperativeDanger, a.Trust.Snapshot(), a.Neighbors.Count())
	}
	return s
}

func TestSimulationIsDeterministic(t *testing.T) {
	a, b := fingerprint(1), fingerprint(1)
	if a != b {
		t.Fatalf("same seed diverged:\n%s\n%s", a, b)
	}
	if fingerprint(2) == a {
		t.Fatal("different seeds gave identical runs; the fingerprint is not sensitive")
	}
}
