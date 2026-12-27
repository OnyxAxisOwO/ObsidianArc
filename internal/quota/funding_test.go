package quota

import (
	"context"
	"math"
	"testing"
)

func TestGroupMultiplierIsRememberedOnTheRequestLedger(t *testing.T) {
	// Without a ledger there is nowhere to keep the snapshot.
	RememberGroupMultiplier(context.Background(), 2)
	if _, ok := GroupMultiplier(context.Background()); ok {
		t.Fatal("multiplier reported without a ledger")
	}

	ctx := WithLedger(context.Background())
	if _, ok := GroupMultiplier(ctx); ok {
		t.Fatal("unset multiplier reported as present")
	}

	RememberGroupMultiplier(ctx, 2.5)
	got, ok := GroupMultiplier(ctx)
	if !ok || got != 2.5 {
		t.Fatalf("multiplier = %v, %v; want 2.5, true", got, ok)
	}
}

func TestGroupMultiplierIgnoresNonPositiveAndNonFiniteValues(t *testing.T) {
	for _, bad := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		ctx := WithLedger(context.Background())
		RememberGroupMultiplier(ctx, bad)
		if got, ok := GroupMultiplier(ctx); ok {
			t.Errorf("RememberGroupMultiplier(%v) stored %v", bad, got)
		}
	}

	// An invalid value does not erase a valid snapshot.
	ctx := WithLedger(context.Background())
	RememberGroupMultiplier(ctx, 1.5)
	RememberGroupMultiplier(ctx, 0)
	if got, ok := GroupMultiplier(ctx); !ok || got != 1.5 {
		t.Fatalf("multiplier after invalid write = %v, %v; want 1.5, true", got, ok)
	}
}
