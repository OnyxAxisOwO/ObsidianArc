package wallet

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database/dbtest"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

func newWalletFixture(t *testing.T) (*Store, *database.DB, user.User) {
	t.Helper()
	ctx := context.Background()
	db, err := database.Open(ctx, dbtest.Either(t, filepath.Join(t.TempDir(), "wallet.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	g, err := group.NewStore(db).Create(ctx, nil, group.CreateInput{Name: "Default", IsDefault: true})
	if err != nil {
		t.Fatal(err)
	}
	u, err := user.NewStore(db).Create(ctx, nil, user.CreateInput{
		Username: "alice", PasswordHash: "x", Role: user.RoleUser, Status: user.StatusActive, GroupID: g.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(db), db, u
}

func TestWalletCreditIdempotencyAndLedger(t *testing.T) {
	store, _, u := newWalletFixture(t)
	ctx := context.Background()

	w1, dup1, err := store.Credit(ctx, nil, EntryInput{
		UserID: u.ID, DeltaMicros: 10 * MicrosPerUnit, Kind: KindTopUp,
		RefType: "order", RefID: "ord_1", IdempotencyKey: "order:ord_1",
	})
	if err != nil || dup1 || w1.BalanceMicros != 10*MicrosPerUnit {
		t.Fatalf("first credit: w=%+v dup=%v err=%v", w1, dup1, err)
	}

	// Replaying the same idempotency key must be a no-op.
	w2, dup2, err := store.Credit(ctx, nil, EntryInput{
		UserID: u.ID, DeltaMicros: 10 * MicrosPerUnit, Kind: KindTopUp,
		RefType: "order", RefID: "ord_1", IdempotencyKey: "order:ord_1",
	})
	if err != nil || !dup2 || w2.BalanceMicros != 10*MicrosPerUnit {
		t.Fatalf("duplicate credit: w=%+v dup=%v err=%v", w2, dup2, err)
	}

	entries, total, err := store.Ledger(ctx, u.ID, 10, 0)
	if err != nil || total != 1 || len(entries) != 1 || entries[0].DeltaMicros != 10*MicrosPerUnit {
		t.Fatalf("ledger: total=%d entries=%+v err=%v", total, entries, err)
	}
}

func TestWalletConcurrentReserveNeverOverspends(t *testing.T) {
	store, _, u := newWalletFixture(t)
	ctx := context.Background()
	if _, _, err := store.Credit(ctx, nil, EntryInput{
		UserID: u.ID, DeltaMicros: 10 * MicrosPerUnit, Kind: KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		holds []Hold
	)
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, err := store.Reserve(ctx, u.ID, "m", MicrosPerUnit)
			if err == nil {
				mu.Lock()
				holds = append(holds, h)
				mu.Unlock()
			} else if !errors.Is(err, ErrInsufficientBalance) {
				t.Errorf("unexpected reserve error: %v", err)
			}
		}()
	}
	wg.Wait()

	if len(holds) != 10 {
		t.Fatalf("reserved %d holds of 1.0 against 10.0 balance, want 10", len(holds))
	}
	bal, err := store.Balance(ctx, nil, u.ID)
	if err != nil || bal.ReservedMicros != 10*MicrosPerUnit || bal.AvailableMicros != 0 {
		t.Fatalf("balance after reserve = %+v, err=%v", bal, err)
	}

	// Settle half for 0.4 each and release the other half; both orders safe.
	for i, h := range holds {
		if i < 5 {
			if _, err := store.Settle(ctx, u.ID, h.ID, 400_000, "usage", h.ID, "turn"); err != nil {
				t.Fatalf("settle %d: %v", i, err)
			}
			// Release after Settle must be a clean no-op.
			if err := store.Release(ctx, u.ID, h.ID); err != nil {
				t.Fatalf("release after settle %d: %v", i, err)
			}
		} else {
			if err := store.Release(ctx, u.ID, h.ID); err != nil {
				t.Fatalf("release %d: %v", i, err)
			}
		}
	}

	final, err := store.Balance(ctx, nil, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	// 10.0 - 5*0.4 = 8.0, 0 reserved.
	if final.BalanceMicros != 8*MicrosPerUnit || final.ReservedMicros != 0 || final.TotalSpent != 2*MicrosPerUnit {
		t.Fatalf("final balance = %+v, want 8.0 balance / 0 reserved / 2.0 spent", final)
	}
}

func TestWalletReclaimExpiredHolds(t *testing.T) {
	store, db, u := newWalletFixture(t)
	ctx := context.Background()
	if _, _, err := store.Credit(ctx, nil, EntryInput{
		UserID: u.ID, DeltaMicros: 5 * MicrosPerUnit, Kind: KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}
	h, err := store.Reserve(ctx, u.ID, "m", 2*MicrosPerUnit)
	if err != nil {
		t.Fatal(err)
	}
	// Backdate expiry.
	if _, err := db.Exec(ctx, `UPDATE wallet_holds SET expires_at = ? WHERE id = ?`,
		time.Now().Add(-time.Minute).UnixMilli(), h.ID); err != nil {
		t.Fatal(err)
	}
	n, err := store.ReclaimExpiredHolds(ctx)
	if err != nil || n != 1 {
		t.Fatalf("reclaimed %d (err %v), want 1", n, err)
	}
	bal, err := store.Balance(ctx, nil, u.ID)
	if err != nil || bal.ReservedMicros != 0 || bal.AvailableMicros != 5*MicrosPerUnit {
		t.Fatalf("after reclaim balance = %+v", bal)
	}
}

func TestWalletIdempotencyRaceAcrossUsersNeverMutatesSecondBalance(t *testing.T) {
	store, db, alice := newWalletFixture(t)
	ctx := context.Background()
	bob, err := user.NewStore(db).Create(ctx, nil, user.CreateInput{
		Username: "bob", PasswordHash: "x", Role: user.RoleUser, Status: user.StatusActive, GroupID: alice.GroupID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Race two different accounts with the same global idempotency key:
	// exactly one credit must land, and the loser must keep 0 balance with 0 ledger rows.
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners := 0
	for _, uid := range []string{alice.ID, bob.ID} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			_, dup, err := store.Credit(ctx, nil, EntryInput{
				UserID:         id,
				DeltaMicros:    7 * MicrosPerUnit,
				Kind:           KindTopUp,
				IdempotencyKey: "shared-key-race",
			})
			if err != nil {
				t.Errorf("credit %s: %v", id, err)
				return
			}
			if !dup {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}(uid)
	}
	close(start)
	wg.Wait()

	if winners != 1 {
		t.Fatalf("winners = %d, want 1", winners)
	}
	aBal, _ := store.Balance(ctx, nil, alice.ID)
	bBal, _ := store.Balance(ctx, nil, bob.ID)
	if aBal.BalanceMicros+bBal.BalanceMicros != 7*MicrosPerUnit {
		t.Fatalf("combined balances = %d + %d, want %d (unrecorded balance mutation!)",
			aBal.BalanceMicros, bBal.BalanceMicros, 7*MicrosPerUnit)
	}
}

func TestWalletArithmeticGuardsAgainstInt64OverflowAndUnderflow(t *testing.T) {
	store, db, u := newWalletFixture(t)
	ctx := context.Background()

	// MinInt64 delta must be rejected rather than overflowing negation or addition.
	if _, _, err := store.Apply(ctx, nil, EntryInput{
		UserID: u.ID, DeltaMicros: math.MinInt64, Kind: KindUsage, AllowNegative: true,
	}); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("MinInt64 delta got %v, want ErrInvalidAmount", err)
	}

	// Seed a deeply negative balance with a positive hold: deducting without
	// AllowNegative must return ErrInsufficientBalance, never underflow and pass.
	now := time.Now().UnixMilli()
	if _, err := db.Exec(ctx,
		`INSERT INTO wallets (user_id, balance_micros, reserved_micros, total_recharged, total_spent, updated_at)
		 VALUES (?, ?, ?, 0, 0, ?)`,
		u.ID, math.MinInt64+1000, int64(2000), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Apply(ctx, nil, EntryInput{
		UserID: u.ID, DeltaMicros: -500, Kind: KindAdjust, AllowNegative: false,
	}); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("deduct on deeply negative balance with reserve got %v, want ErrInsufficientBalance", err)
	}

	// Cumulative total_recharged overflow must be rejected cleanly.
	if _, err := db.Exec(ctx,
		`UPDATE wallets SET balance_micros = 0, reserved_micros = 0, total_recharged = ? WHERE user_id = ?`,
		int64(math.MaxInt64-10), u.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Credit(ctx, nil, EntryInput{
		UserID: u.ID, DeltaMicros: 100, Kind: KindTopUp,
	}); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("total_recharged overflow got %v, want ErrInvalidAmount", err)
	}
}
