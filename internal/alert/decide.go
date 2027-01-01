package alert

import (
	"slices"
	"sync"
	"time"

	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/store"
)

const (
	// HomeTrustWindow is how long a home presence claim stays trusted after its last evidence.
	HomeTrustWindow = 12 * time.Hour
	// LANProofWindow is how long a challenged phone has to prove LAN before its home claim loses trust.
	LANProofWindow = 30 * time.Second
	// BackoffQuietReset resets burst backoff after this duration without events for a key.
	BackoffQuietReset = 10 * time.Minute
)

// Delivery says how APNs should present a notification on the phone.
type Delivery string

const (
	DeliveryLoud   Delivery = "loud"   // time-sensitive, default sound, priority 10
	DeliveryActive Delivery = "active" // active, default sound, priority 10 (system alerts only)
	DeliveryQuiet  Delivery = "quiet"  // passive, no sound, priority 5, expiration 0
)

// ChallengeTarget identifies a household user's phone that must prove LAN within 30 s.
type ChallengeTarget struct {
	UserID  string
	TokenID string
}

// Decision is the result of evaluating notification rules for one (user, event).
type Decision struct {
	Delivery       Delivery
	QuietIfHome    bool
	ChallengeUsers []ChallengeTarget
}

// DecideInput holds all inputs needed to make a pure notification decision for one user.
type DecideInput struct {
	Now           time.Time
	Location      *time.Location
	Event         model.Event
	User          model.User
	IsTest        bool
	LookupErr     error
	Prefs         model.NotificationPrefs
	Muted         bool
	OwnPresence   *store.Presence
	OtherHome     []store.Presence // presence rows of unrestricted household users (camera_ids == nil)
	IsTrustedHome func(p store.Presence, now time.Time) bool
}

func isProblemLabel(label string) bool {
	return slices.Contains(Problems, label)
}

// Decide evaluates delivery priority for one (user, event) before burst backoff.
// Order:
//  1. System alerts (camera_offline, disk, archive) -> active with sound, never time-sensitive.
//  2. Rule test -> loud, skipping mutes, night, home and backoff.
//  3. Any store/lookup error -> loud.
//  4. Camera muted for this user -> quiet.
//  5. Night window in box local timezone -> loud, with no home check.
//  6. quiet_when_home on:
//     - own trusted home claim first -> loud + quiet_if_home
//     - else another unrestricted household user has a trusted home claim -> quiet + challenge them
//     - else -> loud + quiet_if_home (so a phone whose geofence missed entry can prove LAN in NSE)
//  7. Otherwise -> loud.
func Decide(in DecideInput) Decision {
	if isProblemLabel(in.Event.Label) {
		return Decision{Delivery: DeliveryActive}
	}
	if in.IsTest {
		return Decision{Delivery: DeliveryLoud}
	}
	if in.LookupErr != nil {
		return Decision{Delivery: DeliveryLoud}
	}
	if in.Muted {
		return Decision{Delivery: DeliveryQuiet}
	}
	if in.Prefs.Night != nil {
		loc := in.Location
		if loc == nil {
			loc = time.UTC
		}
		if in.Prefs.Night.Has(in.Now.In(loc)) {
			return Decision{Delivery: DeliveryLoud}
		}
	}
	if in.Prefs.QuietWhenHome {
		trusted := in.IsTrustedHome
		if trusted == nil {
			trusted = func(p store.Presence, now time.Time) bool {
				return p.State == "home" && now.Sub(p.SeenAt) < HomeTrustWindow
			}
		}
		// Check this user's own claim first so two stale home claims never silence each other.
		if in.OwnPresence != nil && trusted(*in.OwnPresence, in.Now) {
			return Decision{Delivery: DeliveryLoud, QuietIfHome: true}
		}
		// Only unrestricted household users (camera_ids == nil) may rely on another household user's home claim.
		if in.User.CameraIDs == nil {
			var challenged []ChallengeTarget
			for _, other := range in.OtherHome {
				if other.UserID != in.User.ID && trusted(other, in.Now) {
					challenged = append(challenged, ChallengeTarget{UserID: other.UserID, TokenID: other.TokenID})
				}
			}
			if len(challenged) > 0 {
				return Decision{Delivery: DeliveryQuiet, ChallengeUsers: challenged}
			}
		}
		return Decision{Delivery: DeliveryLoud, QuietIfHome: true}
	}
	return Decision{Delivery: DeliveryLoud}
}

type presenceChallenge struct {
	tokenID  string
	deadline time.Time
}

type lanProof struct {
	tokenID string
	at      time.Time
}

// PresenceTracker tracks in-memory 30 s LAN-proof challenges and recent LAN proofs.
type PresenceTracker struct {
	mu         sync.Mutex
	challenges map[string]presenceChallenge
	lastLAN    map[string]lanProof
}

func NewPresenceTracker() *PresenceTracker {
	return &PresenceTracker{
		challenges: map[string]presenceChallenge{},
		lastLAN:    map[string]lanProof{},
	}
}

// IsTrustedHome says whether p is currently trusted as home at now.
func (t *PresenceTracker) IsTrustedHome(p store.Presence, now time.Time) bool {
	if p.State != "home" {
		return false
	}
	if now.Sub(p.SeenAt) >= HomeTrustWindow {
		return false
	}
	t.mu.Lock()
	c, challenged := t.challenges[p.UserID]
	t.mu.Unlock()
	if challenged && c.tokenID == p.TokenID && !now.Before(c.deadline) {
		return false
	}
	return true
}

// StartChallenge begins a 30 s LAN-proof countdown for (userID, tokenID) unless one is already active/expired
// for that same phone token.
func (t *PresenceTracker) StartChallenge(userID, tokenID string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c, ok := t.challenges[userID]; ok && c.tokenID == tokenID {
		return
	}
	t.challenges[userID] = presenceChallenge{tokenID: tokenID, deadline: now.Add(LANProofWindow)}
}

// ProvedLANSince reports whether (userID, tokenID) submitted a fresh LAN proof at or after since.
func (t *PresenceTracker) ProvedLANSince(userID, tokenID string, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	t.mu.Lock()
	lp, ok := t.lastLAN[userID]
	t.mu.Unlock()
	return ok && lp.tokenID == tokenID && !lp.at.Before(since)
}

// OnPresenceUpdate clears pending/expired challenges on fresh LAN proof, state change, or phone switch.
func (t *PresenceTracker) OnPresenceUpdate(userID, tokenID, prevState, newState, source string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if source == "lan" && newState == "home" {
		delete(t.challenges, userID)
		t.lastLAN[userID] = lanProof{tokenID: tokenID, at: now}
		return
	}
	if newState != "home" || prevState != newState {
		delete(t.challenges, userID)
		if newState != "home" {
			delete(t.lastLAN, userID)
		}
		return
	}
	if c, ok := t.challenges[userID]; ok && c.tokenID != tokenID {
		delete(t.challenges, userID)
	}
}

// OnPresenceDelete removes any challenge and LAN proof for userID.
func (t *PresenceTracker) OnPresenceDelete(userID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.challenges, userID)
	delete(t.lastLAN, userID)
}

// BackoffKey scopes burst backoff by user, camera, and whether the event is a person.
type BackoffKey struct {
	UserID   string
	CameraID string
	IsPerson bool
}

type burstState struct {
	startedAt   time.Time
	lastEvent   time.Time
	lastLoudAt  time.Time
	lastLoudGen uint64
	nextMark    int
}

// Backoff throttles loud event pushes on a 0, 5, 15, 30, 45, 60... minute schedule per key,
// converting events between marks to quiet.
type Backoff struct {
	mu     sync.Mutex
	gen    uint64
	bursts map[BackoffKey]*burstState
	pruned time.Time
}

func NewBackoff() *Backoff {
	return &Backoff{bursts: map[BackoffKey]*burstState{}}
}

// MarkOffset returns the buzz offset from burst start for mark n (0, 5, 15, 30, 45, 60... minutes).
func MarkOffset(n int) time.Duration {
	switch n {
	case 0:
		return 0
	case 1:
		return 5 * time.Minute
	case 2:
		return 15 * time.Minute
	default:
		return time.Duration(30+(n-3)*15) * time.Minute
	}
}

// Allow decides whether a loud alert for key should buzz at now or be downgraded to quiet.
// When loud is true, gen identifies this buzz slot so OnLoudSendFailed can reset it if APNs delivery fails.
func (b *Backoff) Allow(key BackoffKey, now time.Time) (loud bool, gen uint64, lastLoudAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Sub(b.pruned) >= time.Minute {
		for k, st := range b.bursts {
			if now.Sub(st.lastEvent) >= BackoffQuietReset {
				delete(b.bursts, k)
			}
		}
		b.pruned = now
	}
	st := b.bursts[key]
	if st == nil || now.Sub(st.lastEvent) >= BackoffQuietReset || now.Before(st.startedAt) {
		b.gen++
		b.bursts[key] = &burstState{
			startedAt:   now,
			lastEvent:   now,
			lastLoudAt:  now,
			lastLoudGen: b.gen,
			nextMark:    1,
		}
		return true, b.gen, now
	}
	st.lastEvent = now
	elapsed := now.Sub(st.startedAt)
	if elapsed >= MarkOffset(st.nextMark) {
		for MarkOffset(st.nextMark) <= elapsed {
			st.nextMark++
		}
		b.gen++
		st.lastLoudAt = now
		st.lastLoudGen = b.gen
		return true, b.gen, now
	}
	return false, 0, st.lastLoudAt
}

// OnLoudSendFailed resets key when the loud APNs delivery for gen fails, so failed delivery never eats a buzz slot.
func (b *Backoff) OnLoudSendFailed(key BackoffKey, gen uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if st, ok := b.bursts[key]; ok && (gen == 0 || st.lastLoudGen == gen) {
		delete(b.bursts, key)
	}
}

// ResetUser clears all backoff bursts for userID (e.g. when their presence changes or the user is deleted).
func (b *Backoff) ResetUser(userID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.bursts {
		if k.UserID == userID {
			delete(b.bursts, k)
		}
	}
}
