package quota

import (
	"context"
	"math"
	"sync"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/bonus"
)

// funding is what bonus bars, a prepaid wallet hold, or an unlimited exemption
// paid of one reservation.
type funding struct {
	mu    sync.Mutex
	holds []bonus.Hold
	// Whether the windows were reserved against as well, which is when the
	// bars covered only part.
	windows       bool
	holdsReleased bool
	// unlimited marks a turn whose ReserveFor skipped reserveAllowance because
	// the account has no active quota limits, so SettleTurn still counts its
	// request in the usage summary windows.
	unlimited bool
	// Prepaid wallet hold when this turn is funded by wallet balance.
	walletHoldID  string
	walletUserID  string
	walletModelID string
	walletSettled bool
}

// The reservation is made when a turn is authorised and settled when it is
// recorded, in two places that share nothing but the request they belong to.
// A ledger in the request's context is how the second finds the first: one per
// request, made where the request enters, so nothing a client sends can make
// two requests share one.
type ledgerKey struct{}

type ledger struct {
	mu      sync.Mutex
	pending []*funding
	// groupMultiplier is the multiplier the request is priced with. Settlement
	// reads it instead of the group row, which an operator can edit while the
	// turn is in flight. One snapshot is kept per request: current server flows
	// make at most one reservation/turn per request, and a future multi-turn
	// handler should attach the multiplier per funding instead.
	groupMultiplier    float64
	groupMultiplierSet bool
}

// WithLedger is the context a request runs in.
func WithLedger(ctx context.Context) context.Context {
	return context.WithValue(ctx, ledgerKey{}, &ledger{})
}

func validGroupMultiplier(mult float64) bool {
	return mult > 0 && !math.IsInf(mult, 0)
}

// RememberGroupMultiplier freezes the group billing multiplier the request is
// priced with in that request's ledger. The guard calls it before ReserveFor
// so reservation and settlement read the same value. Non-positive or
// non-finite values are ignored: they cannot price a reservation and must not
// become a snapshot.
func RememberGroupMultiplier(ctx context.Context, mult float64) {
	if !validGroupMultiplier(mult) {
		return
	}
	l, ok := ctx.Value(ledgerKey{}).(*ledger)
	if !ok {
		return
	}
	l.mu.Lock()
	l.groupMultiplier = mult
	l.groupMultiplierSet = true
	l.mu.Unlock()
}

// GroupMultiplier returns the multiplier frozen for this request, if its
// ledger carries one. A request without a ledger or a snapshot reports false
// so settlement can fall back to the live group row.
func GroupMultiplier(ctx context.Context) (float64, bool) {
	l, ok := ctx.Value(ledgerKey{}).(*ledger)
	if !ok {
		return 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.groupMultiplierSet || !validGroupMultiplier(l.groupMultiplier) {
		return 0, false
	}
	return l.groupMultiplier, true
}

// noted files the funding of a reservation, if it has any and there is a
// ledger to file it in, and hands the reservation back.
func (s *Service) noted(ctx context.Context, res Reservation) Reservation {
	if res.funding == nil {
		return res
	}
	if l, ok := ctx.Value(ledgerKey{}).(*ledger); ok {
		l.mu.Lock()
		l.pending = append(l.pending, res.funding)
		l.mu.Unlock()
	}
	return res
}

// takeFunding is the oldest funding noted in the request and not yet settled.
func takeFunding(ctx context.Context) *funding {
	l, ok := ctx.Value(ledgerKey{}).(*ledger)
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.pending) == 0 {
		return nil
	}
	f := l.pending[0]
	l.pending = l.pending[1:]
	return f
}
