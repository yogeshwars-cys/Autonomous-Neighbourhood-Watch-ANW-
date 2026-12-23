package agent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Milestone 16 (Objective 18): resilience against dishonest peers.
//
// Until now a heartbeat was believed to come from whoever it said it
// came from. The guard closes that and limits what a properly
// identified but dishonest peer can do:
//
//	Impersonation  heartbeats are signed (ed25519). An ID belongs to the
//	               first key seen using it, or to the key the roster
//	               lists for it.
//	Replay         a sender's timestamps must increase.
//	Sybil swarms   newcomers share ONE peer's worth of influence between
//	               them until they have a track record, new identities are
//	               admitted at a limited rate, and only established peers
//	               vote.
//	Drowning out   an agent whose own sensor holds at alert grade raises
//	               ALERT even if every peer claims to be calm.
//	Hoarding       a claimed task that is not finished in reasonable time
//	               is taken back, and the claimant is not trusted with
//	               more.
//
// What it does not do: without a roster, a patient attacker can run many
// identities until all are established, or claim an ID before its owner
// first speaks. Deployments that care must use a roster.

// Identity is an agent's signing key.
type Identity struct {
	Public  ed25519.PublicKey
	private ed25519.PrivateKey
}

// NewIdentity makes a fresh key pair.
func NewIdentity() (Identity, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	return Identity{pub, priv}, err
}

// IdentityFromSeed derives a key pair from 32 bytes.
func IdentityFromSeed(seed []byte) (Identity, error) {
	if len(seed) != ed25519.SeedSize {
		return Identity{}, fmt.Errorf("seed is %d bytes, want %d", len(seed), ed25519.SeedSize)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return Identity{priv.Public().(ed25519.PublicKey), priv}, nil
}

// LoadIdentity reads the key at path, creating it on first use.
func LoadIdentity(path string) (Identity, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil {
			return Identity{}, fmt.Errorf("%s: %w", path, err)
		}
		return IdentityFromSeed(seed)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return Identity{}, err
	}
	id, err := NewIdentity()
	if err != nil {
		return Identity{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Identity{}, err
	}
	// O_EXCL: never overwrite a key another process just created.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Identity{}, err
	}
	defer f.Close()
	_, err = f.WriteString(hex.EncodeToString(id.private.Seed()) + "\n")
	return id, err
}

const (
	// provenAfter and provenAgreements are the track record a newcomer
	// needs before it counts as an individual.
	provenAfter      = time.Minute
	provenAgreements = 20

	// newcomerWeight is the total trust weight all newcomers share.
	newcomerWeight = initialTrust

	maxNewPeersPerMinute = 16
	maxKnownAddresses    = 512

	// maxClaimOverrun is how many times its own estimate a claim may take.
	maxClaimOverrun = 4
	maxStrikes      = 2
)

// Guard is one agent's defence against dishonest peers.
type Guard struct {
	// Roster, when set, lists the only acceptable peers and their keys.
	Roster map[string]ed25519.PublicKey

	// Rejected counts refused heartbeats by reason.
	Rejected map[string]int

	id       Identity
	pins     map[string]ed25519.PublicKey
	lastSent map[string]time.Time
	joined   map[string]time.Time
	recent   []time.Time // admissions in the last minute
	streak   int         // ticks the agent's own sensor has held alert grade
}

// WithGuard signs everything this agent sends and checks everything it
// receives. Every agent in a network must have it, or none.
func (a *Agent) WithGuard(id Identity, roster map[string]ed25519.PublicKey) *Agent {
	a.Guard = &Guard{
		Roster: roster, Rejected: make(map[string]int), id: id,
		pins: make(map[string]ed25519.PublicKey), lastSent: make(map[string]time.Time), joined: make(map[string]time.Time),
	}
	return a
}

// signingBytes is what a signature covers: the whole wire message except
// the signature itself.
func signingBytes(hb Heartbeat) []byte {
	hb.Sig = nil
	raw, _ := json.Marshal(hb)
	return raw
}

func (g *Guard) sign(hb *Heartbeat) {
	hb.Key = g.id.Public
	hb.Sig = ed25519.Sign(g.id.private, signingBytes(*hb))
}

// Sign signs a heartbeat as this identity. Agents do this themselves;
// it is exported for tools that speak the protocol.
func (id Identity) Sign(hb *Heartbeat) { (&Guard{id: id}).sign(hb) }

// admit decides whether a heartbeat may be processed at all. An empty
// reason means yes.
func (g *Guard) admit(self string, hb Heartbeat, now time.Time) string {
	key := ed25519.PublicKey(hb.Key)
	if len(key) != ed25519.PublicKeySize || len(hb.Sig) != ed25519.SignatureSize {
		return "unsigned"
	}
	if hb.ID == "" || hb.ID == self {
		return "claims to be me"
	}
	want, known := g.pins[hb.ID]
	if g.Roster != nil {
		if want, known = g.Roster[hb.ID]; !known {
			return "not on the roster"
		}
	}
	if known && !bytes.Equal(want, key) {
		return "wrong key for this ID"
	}
	if !hb.Timestamp.After(g.lastSent[hb.ID]) {
		return "replayed or out of order"
	}
	if !ed25519.Verify(key, signingBytes(hb), hb.Sig) {
		return "bad signature"
	}
	if _, ok := g.joined[hb.ID]; !ok {
		g.recent = trimBefore(g.recent, now.Add(-time.Minute))
		if g.Roster == nil && len(g.recent) >= maxNewPeersPerMinute {
			return "too many new peers"
		}
		g.recent = append(g.recent, now)
		g.joined[hb.ID] = now
		g.pins[hb.ID] = append(ed25519.PublicKey(nil), key...)
	}
	g.lastSent[hb.ID] = hb.Timestamp
	return ""
}

// established reports whether a peer has earned an individual say.
func (a *Agent) established(id string, now time.Time) bool {
	g := a.Guard
	if g == nil || id == a.State.ID {
		return true
	}
	if g.Roster != nil {
		_, ok := g.Roster[id]
		return ok
	}
	at, ok := g.joined[id]
	return ok && now.Sub(at) >= provenAfter && a.Trust != nil && a.Trust.Agreements(id) >= provenAgreements
}

// shareNewcomerWeight scales unestablished peers down so that together
// they weigh no more than a single newly met peer.
func (a *Agent) shareNewcomerWeight(peers []PeerSignal, now time.Time) {
	if a.Guard == nil {
		return
	}
	total := 0.0
	var fresh []int
	for i, p := range peers {
		if p.Live && !a.established(p.ID, now) {
			fresh = append(fresh, i)
			total += a.Trust.TrustOf(p.ID)
		}
	}
	if total > newcomerWeight {
		for _, i := range fresh {
			peers[i].Scale = newcomerWeight / total
		}
	}
}

// ownAuthority lets sustained first-hand evidence stand on its own. Peers
// can make an agent more suspicious; they must not be able to talk it out
// of what its own sensor keeps showing.
func (a *Agent) ownAuthority() {
	g := a.Guard
	if g == nil {
		return
	}
	_, alert := a.State.effectiveThresholds()
	if a.State.DangerScore < alert {
		g.streak = 0
		return
	}
	if g.streak++; g.streak >= sustainedTicks {
		a.State.Status = StatusAlert
	}
}

// acceptTask applies the rules a dishonest peer would otherwise break: a
// sender speaks only for its own claims, and cannot pull a task away from
// a claimant that is still good.
func (a *Agent) acceptTask(from string, r TaskRecord) bool {
	b := a.Board
	if a.Guard == nil {
		return true
	}
	if r.State != TaskOpen && r.Claimant != from {
		return false
	}
	if r.State == TaskClaimed && b.strikes[from] >= maxStrikes {
		return false
	}
	have, known := b.Record(r.ID)
	if !known {
		return true
	}
	if r.State.terminal() {
		return have.State == TaskClaimed && have.Claimant == from
	}
	// This agent decides for itself when a claim has lapsed.
	return r.Epoch <= have.Epoch
}

// GuardSummary renders what the guard has refused.
func (a *Agent) GuardSummary() string {
	if a.Guard == nil {
		return ""
	}
	s := fmt.Sprintf("  guard: %d identities", len(a.Guard.pins))
	for _, why := range sortedKeys(a.Guard.Rejected) {
		s += fmt.Sprintf(", refused %d (%s)", a.Guard.Rejected[why], why)
	}
	return s
}
