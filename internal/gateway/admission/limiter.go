package admission

import (
	"errors"
	"net/netip"
	"strings"
	"sync"
	"time"
)

var (
	ErrCapacity    = errors.New("session capacity reached")
	ErrPerIPLimit  = errors.New("too many sessions from this address")
	ErrRateLimited = errors.New("too many session requests from this address")
)

const (
	defaultRetryAfter = 30 * time.Second
	cleanupInterval   = time.Minute
	cleanupIdle       = time.Hour
	maxTrackedIPs     = 10000
)

type Options struct {
	MaxActiveSessions int
	MaxSessionsPerIP  int
	CreateInterval    time.Duration
	CreateBurst       int
	Now               func() time.Time
}

type Limiter struct {
	maxActive      int
	maxPerIP       int
	createInterval time.Duration
	createBurst    int
	now            func() time.Time

	mu          sync.Mutex
	total       int
	perIP       map[string]*ipState
	sessions    map[string]string
	lastCleanup time.Time
}

type ipState struct {
	active     int
	lastSeen   time.Time
	tokens     float64
	lastRefill time.Time
}

// Slot is an admission reservation. It is bound to a session ID once the
// session has been created, or released if creation fails.
type Slot struct {
	ip       string
	released bool
	bound    bool
}

func New(options Options) *Limiter {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &Limiter{
		maxActive:      options.MaxActiveSessions,
		maxPerIP:       options.MaxSessionsPerIP,
		createInterval: options.CreateInterval,
		createBurst:    options.CreateBurst,
		now:            now,
		perIP:          make(map[string]*ipState),
		sessions:       make(map[string]string),
		lastCleanup:    now(),
	}
}

// Admit checks the global cap, the per-IP active cap, and the per-IP creation
// rate. On success the caller must either Bind the slot to a session or
// ReleaseSlot if session creation fails.
func (limiter *Limiter) Admit(ip string) (*Slot, time.Duration, error) {
	key := normalizeIP(ip)
	now := limiter.now()

	limiter.mu.Lock()
	defer limiter.mu.Unlock()

	limiter.cleanupLocked(now)

	if limiter.maxActive > 0 && limiter.total >= limiter.maxActive {
		return nil, defaultRetryAfter, ErrCapacity
	}

	state := limiter.perIP[key]
	if state == nil {
		if len(limiter.perIP) >= maxTrackedIPs {
			limiter.evictOldestInactiveLocked()
		}
		if len(limiter.perIP) >= maxTrackedIPs {
			return nil, defaultRetryAfter, ErrCapacity
		}
		state = &ipState{
			tokens:     float64(limiter.createBurst),
			lastRefill: now,
		}
		limiter.perIP[key] = state
	}
	state.lastSeen = now

	if limiter.maxPerIP > 0 && state.active >= limiter.maxPerIP {
		return nil, defaultRetryAfter, ErrPerIPLimit
	}

	if limiter.createInterval > 0 && limiter.createBurst > 0 {
		limiter.refillLocked(state, now)
		if state.tokens < 1 {
			wait := time.Duration((1 - state.tokens) * float64(limiter.createInterval))
			if wait <= 0 {
				wait = limiter.createInterval
			}
			if wait > time.Hour {
				wait = time.Hour
			}
			return nil, wait, ErrRateLimited
		}
		state.tokens--
	}

	state.active++
	limiter.total++
	return &Slot{ip: key}, 0, nil
}

// Bind associates a successfully created session with its admission slot.
func (limiter *Limiter) Bind(sessionID string, slot *Slot) {
	if sessionID == "" || slot == nil {
		return
	}

	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if slot.released || slot.bound {
		return
	}
	slot.bound = true
	limiter.sessions[sessionID] = slot.ip
}

// ReleaseSlot releases an admission slot when session creation fails. The
// creation-rate token is refunded so retries caused by temporary worker
// unavailability do not consume the user's budget.
func (limiter *Limiter) ReleaseSlot(slot *Slot) {
	if slot == nil {
		return
	}

	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if slot.released || slot.bound {
		return
	}
	slot.released = true
	limiter.releaseIPLocked(slot.ip)

	if limiter.createInterval > 0 && limiter.createBurst > 0 {
		if state := limiter.perIP[slot.ip]; state != nil {
			state.tokens += 1
			if state.tokens > float64(limiter.createBurst) {
				state.tokens = float64(limiter.createBurst)
			}
		}
	}
}

// Release releases the slot bound to a deleted session. It is idempotent.
func (limiter *Limiter) Release(sessionID string) {
	if sessionID == "" {
		return
	}

	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	ip, exists := limiter.sessions[sessionID]
	if !exists {
		return
	}
	delete(limiter.sessions, sessionID)
	limiter.releaseIPLocked(ip)
}

func (limiter *Limiter) releaseIPLocked(ip string) {
	if limiter.total > 0 {
		limiter.total--
	}
	state := limiter.perIP[ip]
	if state == nil {
		return
	}
	if state.active > 0 {
		state.active--
	}
	state.lastSeen = limiter.now()
}

func (limiter *Limiter) refillLocked(state *ipState, now time.Time) {
	if state.lastRefill.IsZero() {
		state.lastRefill = now
		return
	}
	elapsed := now.Sub(state.lastRefill)
	if elapsed <= 0 {
		return
	}
	state.tokens += float64(elapsed) / float64(limiter.createInterval)
	if state.tokens > float64(limiter.createBurst) {
		state.tokens = float64(limiter.createBurst)
	}
	state.lastRefill = now
}

func (limiter *Limiter) cleanupLocked(now time.Time) {
	if now.Sub(limiter.lastCleanup) < cleanupInterval {
		return
	}
	limiter.lastCleanup = now
	for key, state := range limiter.perIP {
		if state.active == 0 && now.Sub(state.lastSeen) >= cleanupIdle {
			delete(limiter.perIP, key)
		}
	}
}

func (limiter *Limiter) evictOldestInactiveLocked() {
	var oldestKey string
	var oldest time.Time
	for key, state := range limiter.perIP {
		if state.active != 0 {
			continue
		}
		if oldestKey == "" || state.lastSeen.Before(oldest) {
			oldestKey = key
			oldest = state.lastSeen
		}
	}
	if oldestKey != "" {
		delete(limiter.perIP, oldestKey)
	}
}

func normalizeIP(raw string) string {
	raw = strings.TrimSpace(raw)
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return raw
	}
	addr = addr.Unmap()
	if addr.Is6() {
		if prefix, err := addr.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}
