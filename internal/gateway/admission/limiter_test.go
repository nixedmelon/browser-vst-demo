package admission

import (
	"errors"
	"testing"
	"time"
)

func testLimiter(now *time.Time, options Options) *Limiter {
	options.Now = func() time.Time { return *now }
	return New(options)
}

func TestPerIPActiveLimitAndRelease(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter := testLimiter(&now, Options{MaxActiveSessions: 10, MaxSessionsPerIP: 1})

	slot, _, err := limiter.Admit("203.0.113.10")
	if err != nil {
		t.Fatalf("first admit: %v", err)
	}
	limiter.Bind("session-1", slot)

	if _, _, err := limiter.Admit("203.0.113.10"); !errors.Is(err, ErrPerIPLimit) {
		t.Fatalf("second admit error = %v, want %v", err, ErrPerIPLimit)
	}
	if _, _, err := limiter.Admit("203.0.113.11"); err != nil {
		t.Fatalf("different IP admit: %v", err)
	}

	limiter.Release("session-1")
	limiter.Release("session-1") // idempotent
	if slot, _, err := limiter.Admit("203.0.113.10"); err != nil {
		t.Fatalf("admit after release: %v", err)
	} else {
		limiter.ReleaseSlot(slot)
	}
}

func TestGlobalActiveLimit(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter := testLimiter(&now, Options{MaxActiveSessions: 1})

	first, _, err := limiter.Admit("203.0.113.10")
	if err != nil {
		t.Fatalf("first admit: %v", err)
	}
	limiter.Bind("session-1", first)

	if _, retry, err := limiter.Admit("203.0.113.11"); !errors.Is(err, ErrCapacity) {
		t.Fatalf("second admit error = %v, want %v", err, ErrCapacity)
	} else if retry <= 0 {
		t.Fatal("capacity rejection has no retry delay")
	}

	limiter.Release("session-1")
	if slot, _, err := limiter.Admit("203.0.113.11"); err != nil {
		t.Fatalf("admit after release: %v", err)
	} else {
		limiter.ReleaseSlot(slot)
	}
}

func TestCreationRateAndRefund(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter := testLimiter(&now, Options{
		CreateInterval: 10 * time.Minute,
		CreateBurst:    1,
	})

	slot, _, err := limiter.Admit("203.0.113.10")
	if err != nil {
		t.Fatalf("first admit: %v", err)
	}
	limiter.ReleaseSlot(slot) // failed session creation refunds the token

	if _, _, err := limiter.Admit("203.0.113.10"); err != nil {
		t.Fatalf("admit after refund: %v", err)
	}

	if _, retry, err := limiter.Admit("203.0.113.10"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("rate error = %v, want %v", err, ErrRateLimited)
	} else if retry <= 0 || retry > time.Hour {
		t.Fatalf("rate retry = %s, want (0, 1h]", retry)
	}

	now = now.Add(10 * time.Minute)
	if slot, _, err := limiter.Admit("203.0.113.10"); err != nil {
		t.Fatalf("admit after refill: %v", err)
	} else {
		limiter.ReleaseSlot(slot)
	}
}

func TestIPv6AddressesAreGroupedByPrefix(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter := testLimiter(&now, Options{MaxSessionsPerIP: 1})

	slot, _, err := limiter.Admit("2001:db8:1:2::1")
	if err != nil {
		t.Fatalf("first admit: %v", err)
	}
	limiter.Bind("session-1", slot)

	if _, _, err := limiter.Admit("2001:db8:1:2::2"); !errors.Is(err, ErrPerIPLimit) {
		t.Fatalf("same /64 error = %v, want %v", err, ErrPerIPLimit)
	}
	if _, _, err := limiter.Admit("2001:db8:1:3::1"); err != nil {
		t.Fatalf("different /64 admit: %v", err)
	}
}

func TestReleaseSlotDoesNotDoubleReleaseBoundSession(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter := testLimiter(&now, Options{MaxActiveSessions: 1})

	slot, _, err := limiter.Admit("203.0.113.10")
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	limiter.Bind("session-1", slot)
	limiter.ReleaseSlot(slot)
	limiter.Release("session-1")

	if next, _, err := limiter.Admit("203.0.113.11"); err != nil {
		t.Fatalf("admit after release: %v", err)
	} else {
		limiter.ReleaseSlot(next)
	}
}
