package agent

import (
	"testing"
	"time"
)

// ── Milestone 8: CorrelationTracker ─────────────────────────────────

func TestCorrelationRequiresMinimumSamples(t *testing.T) {
	c := NewCorrelationTracker()
	now := time.Now()

	// Two peers lighting up together, but not enough times to be
	// anything but coincidence.
	for i := 0; i < correlationMinSamples-1; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		c.Note("a", at)
		c.Note("b", at.Add(time.Second))
	}

	if pairs := c.Pairs(); len(pairs) != 0 {
		t.Errorf("Pairs() returned %d pairs below correlationMinSamples=%d — coincidence must not be reported as evidence",
			len(pairs), correlationMinSamples)
	}
}

func TestCorrelationDetectsCoOccurrence(t *testing.T) {
	c := NewCorrelationTracker()
	now := time.Now()

	// Ten rounds, a and b always within the window of each other.
	for i := 0; i < 10; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		c.Note("a", at)
		c.Note("b", at.Add(time.Second))
	}

	pairs := c.Pairs()
	if len(pairs) != 1 {
		t.Fatalf("Pairs() = %d, want exactly the (a,b) pair", len(pairs))
	}
	p := pairs[0]
	if p.A != "a" || p.B != "b" {
		t.Errorf("pair = (%s,%s), want (a,b)", p.A, p.B)
	}
	if p.Samples != 10 {
		t.Errorf("samples = %d, want 10", p.Samples)
	}
	if !floatsClose(p.Rate, 1.0, 1e-9) {
		t.Errorf("rate = %.3f, want 1.0 for peers that always light up together", p.Rate)
	}
	if p.Rate < correlationConfidenceFloor {
		t.Error("a perfectly correlated pair must clear the confidence floor")
	}
}

func TestCorrelationIgnoresSightingsOutsideWindow(t *testing.T) {
	c := NewCorrelationTracker()
	now := time.Now()

	// Both peers light up plenty of times, but never within
	// correlationWindow of each other.
	for i := 0; i < 10; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		c.Note("a", at)
		c.Note("b", at.Add(correlationWindow+time.Second))
	}

	for _, p := range c.Pairs() {
		if p.Rate >= correlationConfidenceFloor {
			t.Errorf("pair (%s,%s) rate %.3f cleared the floor despite never co-occurring within the window",
				p.A, p.B, p.Rate)
		}
	}
}

func TestCorrelationCreditsEachPeerOncePerSighting(t *testing.T) {
	// A chatty peer alerting repeatedly inside one window must not
	// inflate its correlation with a peer that alerted once.
	c := NewCorrelationTracker()
	now := time.Now()

	for i := 0; i < 10; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		c.Note("noisy", at)
		c.Note("noisy", at.Add(100*time.Millisecond))
		c.Note("noisy", at.Add(200*time.Millisecond))
		c.Note("quiet", at.Add(300*time.Millisecond))
	}

	pairs := c.Pairs()
	if len(pairs) != 1 {
		t.Fatalf("Pairs() = %d, want 1", len(pairs))
	}
	// quiet lit up 10 times, noisy 30. min = 10, and quiet co-occurred
	// with noisy on all 10 rounds — exactly once credited per round.
	if pairs[0].CoOccurrences != 10 {
		t.Errorf("co-occurrences = %d, want 10 — each distinct peer must be credited at most once per sighting",
			pairs[0].CoOccurrences)
	}
	if !floatsClose(pairs[0].Rate, 1.0, 1e-9) {
		t.Errorf("rate = %.3f, want 1.0", pairs[0].Rate)
	}
}

func TestCorrelationNeverPairsAnEntityWithItself(t *testing.T) {
	c := NewCorrelationTracker()
	now := time.Now()
	for i := 0; i < 20; i++ {
		c.Note("a", now.Add(time.Duration(i)*time.Second))
	}
	for _, p := range c.Pairs() {
		if p.A == p.B {
			t.Error("an entity was correlated with itself")
		}
	}
}

func TestCorrelationEntityCapacityIsBounded(t *testing.T) {
	c := NewCorrelationTracker()
	now := time.Now()

	// Far more distinct peers than the tracker keeps counts for — the
	// axis the sighting buffer alone does not bound, since the counts
	// are cumulative across windows.
	for i := 0; i < correlationEntityCapacity*5; i++ {
		id := EntityID("peer-" + string(rune('A'+i%26)) + string(rune('a'+i/26)))
		c.Note(id, now.Add(time.Duration(i)*time.Minute))
	}

	c.mu.Lock()
	entities, pairsHeld := len(c.totals), len(c.cooccur)
	buffered := len(c.recent)
	c.mu.Unlock()

	if entities > correlationEntityCapacity {
		t.Errorf("tracking %d entities, exceeding correlationEntityCapacity=%d", entities, correlationEntityCapacity)
	}
	if max := correlationEntityCapacity * correlationEntityCapacity; pairsHeld > max {
		t.Errorf("holding %d pairs, above the %d implied by the entity cap", pairsHeld, max)
	}
	if buffered > sightingBufferSize {
		t.Errorf("sighting buffer holds %d, above sightingBufferSize=%d", buffered, sightingBufferSize)
	}
}

func TestCorrelationEvictsTheQuietestEntity(t *testing.T) {
	c := NewCorrelationTracker()
	now := time.Now()

	// One loud peer, then enough distinct quiet peers to force eviction.
	for i := 0; i < 50; i++ {
		c.Note("loud", now.Add(time.Duration(i)*time.Minute))
	}
	for i := 0; i < correlationEntityCapacity*2; i++ {
		id := EntityID("quiet-" + string(rune('A'+i%26)) + string(rune('a'+i/26)))
		c.Note(id, now.Add(time.Duration(100+i)*time.Minute))
	}

	if c.Total("loud") == 0 {
		t.Error("the loudest entity — the one carrying the most evidence — must survive eviction")
	}
}

func TestCorrelationPairsAreDeterministicAndNormalized(t *testing.T) {
	c := NewCorrelationTracker()
	now := time.Now()

	// Note b BEFORE a, so an un-normalized pair key would order them
	// the other way round.
	for i := 0; i < 10; i++ {
		at := now.Add(time.Duration(i) * time.Minute)
		c.Note("b", at)
		c.Note("a", at.Add(time.Second))
	}

	pairs := c.Pairs()
	if len(pairs) != 1 {
		t.Fatalf("Pairs() = %d, want 1 — (a,b) and (b,a) must land on the same counter", len(pairs))
	}
	if pairs[0].A != "a" || pairs[0].B != "b" {
		t.Errorf("pair = (%s,%s), want normalized (a,b)", pairs[0].A, pairs[0].B)
	}
}
