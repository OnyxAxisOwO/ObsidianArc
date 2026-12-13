package quota

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database/dbtest"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/wallet"
)

type coexistFixture struct {
	svc    *Service
	db     *database.DB
	groups *group.Store
	users  *user.Store
	wallet *wallet.Store
}

func newCoexistFixture(t *testing.T, windowCredits float64) *coexistFixture {
	t.Helper()
	svc, db := newServiceOn(t, dbtest.Either(t, filepath.Join(t.TempDir(), "coexist.db")))
	groups := group.NewStore(db)
	wallets := wallet.NewStore(db)
	svc.SetGroups(groups)
	svc.SetWallet(wallets)
	if windowCredits > 0 {
		if _, err := svc.Policies().Save(context.Background(), nil, Policy{
			Scope:   ScopeGlobal,
			Windows: map[Window]Limits{Window5H: limits(true, nil, nil, ptrFloat(windowCredits))},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return &coexistFixture{svc: svc, db: db, groups: groups, users: user.NewStore(db), wallet: wallets}
}

func (f *coexistFixture) makeAccount(t *testing.T, name string, mode group.BillingMode, mult float64) user.User {
	t.Helper()
	ctx := context.Background()
	g, err := f.groups.Create(ctx, nil, group.CreateInput{
		Name:              "grp-" + name,
		BillingMode:       mode,
		BillingMultiplier: mult,
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err := f.users.Create(ctx, nil, user.CreateInput{
		Username: name, PasswordHash: "x", Role: user.RoleUser, Status: user.StatusActive, GroupID: g.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestCoexistQuotaThenWalletFallbackAndLegacyZeroBalanceError(t *testing.T) {
	f := newCoexistFixture(t, 5)
	ctx := context.Background()
	u := f.makeAccount(t, "alice", group.BillingQuotaThenWallet, 1)

	// 1. Spend the entire 5-credit rolling quota window.
	c1 := WithLedger(ctx)
	res1, err := f.svc.ReserveFor(c1, u, "m", Estimate{Tokens: 500, Credits: 5}, nil)
	if err != nil {
		t.Fatal(err)
	}
	src1, err := f.svc.SettleTurnWithRef(c1, u, Estimate{Tokens: 500, Credits: 5}, "req1")
	if err != nil || src1 != "quota" {
		t.Fatalf("first turn src=%q err=%v", src1, err)
	}
	_ = f.svc.Release(ctx, u.ID, res1)

	// 2. With 0 wallet balance, next turn returns the original quota_exceeded error (lossless upgrade!).
	if _, err := f.svc.ReserveFor(WithLedger(ctx), u, "m", Estimate{Tokens: 200, Credits: 2}, nil); err == nil {
		t.Fatal("expected quota_exceeded with empty wallet")
	} else if _, ok := AsExceeded(err); !ok {
		t.Fatalf("expected ExceededError, got %v", err)
	}

	// 3. Top up wallet with 10 units -> next turn seamlessly falls back to wallet!
	if _, _, err := f.wallet.Credit(ctx, nil, wallet.EntryInput{
		UserID: u.ID, DeltaMicros: 10 * wallet.MicrosPerUnit, Kind: wallet.KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}
	c2 := WithLedger(ctx)
	res2, err := f.svc.ReserveFor(c2, u, "m", Estimate{Tokens: 200, Credits: 2}, nil)
	if err != nil {
		t.Fatalf("wallet fallback failed: %v", err)
	}
	src2, err := f.svc.SettleTurnWithRef(c2, u, Estimate{Tokens: 150, Credits: 1.5}, "req2")
	if err != nil || src2 != "wallet" {
		t.Fatalf("second turn src=%q err=%v", src2, err)
	}
	_ = f.svc.Release(ctx, u.ID, res2)

	bal, err := f.wallet.Balance(ctx, nil, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 8_500_000 || bal.ReservedMicros != 0 {
		t.Fatalf("wallet after fallback = %+v, want 8.5 balance / 0 reserved", bal)
	}
}

func TestCoexistWalletOnlyAndWalletThenQuota(t *testing.T) {
	f := newCoexistFixture(t, 10)
	ctx := context.Background()

	// wallet_only refuses with 402 insufficient_balance even when quota window has 10 credits.
	wOnly := f.makeAccount(t, "bob", group.BillingWalletOnly, 1)
	_, err := f.svc.ReserveFor(WithLedger(ctx), wOnly, "m", Estimate{Credits: 1}, nil)
	if !errors.Is(err, wallet.ErrInsufficientBalance) {
		t.Fatalf("wallet_only empty err = %v, want ErrInsufficientBalance", err)
	}
	var apiErr *httpx.Error
	if !errors.As(TranslateError(err), &apiErr) || apiErr.Status != http.StatusPaymentRequired || apiErr.Code != "insufficient_balance" {
		t.Fatalf("TranslateError = %v, want 402 insufficient_balance", TranslateError(err))
	}

	// wallet_then_quota spends wallet first, then falls back to rolling quota when wallet is empty.
	wtq := f.makeAccount(t, "carol", group.BillingWalletThenQuota, 1)
	if _, _, err := f.wallet.Credit(ctx, nil, wallet.EntryInput{
		UserID: wtq.ID, DeltaMicros: 2 * wallet.MicrosPerUnit, Kind: wallet.KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}
	c1 := WithLedger(ctx)
	r1, err := f.svc.ReserveFor(c1, wtq, "m", Estimate{Credits: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	src1, err := f.svc.SettleTurnWithRef(c1, wtq, Estimate{Credits: 2}, "c1")
	_ = f.svc.Release(ctx, wtq.ID, r1)
	if err != nil || src1 != "wallet" {
		t.Fatalf("wallet_then_quota first src=%q err=%v", src1, err)
	}
	// Wallet is now 0; next turn falls back to rolling quota.
	c2 := WithLedger(ctx)
	r2, err := f.svc.ReserveFor(c2, wtq, "m", Estimate{Credits: 3}, nil)
	if err != nil {
		t.Fatalf("wallet_then_quota fallback to quota failed: %v", err)
	}
	src2, err := f.svc.SettleTurnWithRef(c2, wtq, Estimate{Credits: 3}, "c2")
	_ = f.svc.Release(ctx, wtq.ID, r2)
	if err != nil || src2 != "quota" {
		t.Fatalf("wallet_then_quota fallback src=%q err=%v", src2, err)
	}
}

func TestZeroCostModelCannotBypassQuotaViaEmptyWallet(t *testing.T) {
	svc, db := newServiceOn(t, dbtest.Either(t, filepath.Join(t.TempDir(), "zero-cost.db")))
	ctx := context.Background()
	groups := group.NewStore(db)
	wallets := wallet.NewStore(db)
	users := user.NewStore(db)
	svc.SetGroups(groups)
	svc.SetWallet(wallets)

	reqCap := int64(2)
	if _, err := svc.Policies().Save(ctx, nil, Policy{
		Scope:   ScopeGlobal,
		Windows: map[Window]Limits{Window5H: limits(true, &reqCap, nil, nil)},
	}); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []group.BillingMode{group.BillingQuotaThenWallet, group.BillingWalletThenQuota} {
		g, err := groups.Create(ctx, nil, group.CreateInput{Name: "grp-" + string(mode), BillingMode: mode})
		if err != nil {
			t.Fatal(err)
		}
		u, err := users.Create(ctx, nil, user.CreateInput{
			Username: "u-" + string(mode), PasswordHash: "x", Role: user.RoleUser, Status: user.StatusActive, GroupID: g.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Two zero-cost requests succeed under the 2-request window limit.
		for i := 0; i < 2; i++ {
			res, err := svc.ReserveFor(WithLedger(ctx), u, "free-model", Estimate{Tokens: 10, Credits: 0, CostMicros: 0}, nil)
			if err != nil {
				t.Fatalf("%s turn %d refused unexpectedly: %v", mode, i+1, err)
			}
			_ = svc.Release(ctx, u.ID, res)
		}
		// Third zero-cost request must hit quota_exceeded, NOT slip through a $0 wallet hold.
		if _, err := svc.ReserveFor(WithLedger(ctx), u, "free-model", Estimate{Tokens: 10, Credits: 0, CostMicros: 0}, nil); err == nil {
			t.Fatalf("%s bypassed 2-request limit on zero-cost model with empty wallet", mode)
		} else if _, ok := AsExceeded(err); !ok {
			t.Fatalf("%s expected ExceededError, got %v", mode, err)
		}
	}
}

func TestCoexistConcurrentAndCancelledSettlementLeaksNoReserve(t *testing.T) {
	f := newCoexistFixture(t, 2)
	ctx := context.Background()
	u := f.makeAccount(t, "dana", group.BillingQuotaThenWallet, 1)
	if _, _, err := f.wallet.Credit(ctx, nil, wallet.EntryInput{
		UserID: u.ID, DeltaMicros: 5 * wallet.MicrosPerUnit, Kind: wallet.KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}

	// Fire 10 simultaneous in-flight 1-unit requests against 2 quota + 5 wallet = 7 max admitted.
	// Hold every admitted reservation open until all ReserveFor calls have settled so we prove
	// concurrent callers cannot over-admit past the combined 2 + 5 ceiling.
	const workers = 10
	start := make(chan struct{})
	release := make(chan struct{})
	var reserveDone sync.WaitGroup
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	walletAdmitted := 0
	for i := 0; i < workers; i++ {
		reserveDone.Add(1)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			reqCtx, cancel := context.WithCancel(WithLedger(ctx))
			defer cancel()
			<-start
			res, err := f.svc.ReserveFor(reqCtx, u, "m", Estimate{Tokens: 100, Credits: 1, CostMicros: wallet.MicrosPerUnit}, nil)
			reserveDone.Done()
			if err != nil {
				return
			}
			mu.Lock()
			admitted++
			if res.funding != nil && res.funding.walletHoldID != "" {
				walletAdmitted++
			}
			mu.Unlock()
			<-release
			// Simulate mid-flight client disconnect: settle & release run on WithoutCancel.
			cancel()
			saveCtx := context.WithoutCancel(reqCtx)
			if _, err := f.svc.SettleTurnWithRef(saveCtx, u, Estimate{Tokens: 50, Credits: 0.5, CostMicros: 500_000}, "r-"+string(rune('a'+idx))); err != nil {
				t.Errorf("settle %d: %v", idx, err)
			}
			if err := f.svc.Release(saveCtx, u.ID, res); err != nil {
				t.Errorf("release %d: %v", idx, err)
			}
		}(i)
	}
	close(start)
	reserveDone.Wait()
	close(release)
	wg.Wait()

	if admitted != 7 {
		t.Fatalf("admitted = %d (wallet=%d), want exactly 7 (2 quota + 5 wallet)", admitted, walletAdmitted)
	}
	bal, err := f.wallet.Balance(ctx, nil, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.ReservedMicros != 0 {
		t.Fatalf("leaked wallet reservation after cancelled concurrent turns: %+v", bal)
	}
	wantBal := int64(5*wallet.MicrosPerUnit) - int64(walletAdmitted)*500_000
	if bal.BalanceMicros != wantBal {
		t.Fatalf("wallet balance = %d, want %d (walletAdmitted=%d)", bal.BalanceMicros, wantBal, walletAdmitted)
	}
}
