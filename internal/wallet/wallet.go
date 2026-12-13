// Package wallet owns prepaid account balances stored in exact integer
// micro-units (1 unit = 1,000,000 micros), with atomic row-locked holds and a
// double-entry immutable ledger.
package wallet

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
)

const (
	MicrosPerUnit = model.MicrosPerUnit

	KindTopUp      = "topup"
	KindUsage      = "usage"
	KindRefund     = "refund"
	KindAdjust     = "adjust"
	KindCommission = "commission"
	KindCoupon     = "coupon"

	DefaultHoldTTL = 30 * time.Minute
	MaxLedgerLimit = 200
)

var (
	ErrInsufficientBalance = errors.New("wallet: insufficient balance")
	ErrInvalidAmount       = errors.New("wallet: invalid amount")
)

// Wallet is an account's prepaid balance snapshot.
type Wallet struct {
	UserID          string  `json:"user_id"`
	BalanceMicros   int64   `json:"balance_micros"`
	ReservedMicros  int64   `json:"reserved_micros"`
	AvailableMicros int64   `json:"available_micros"`
	TotalRecharged  int64   `json:"total_recharged"`
	TotalSpent      int64   `json:"total_spent"`
	Balance         float64 `json:"balance"`
	Available       float64 `json:"available"`
	UpdatedAt       int64   `json:"updated_at"`
}

func (w *Wallet) fillDerived() {
	w.AvailableMicros = w.BalanceMicros - w.ReservedMicros
	w.Balance = model.MicrosToUnits(w.BalanceMicros)
	w.Available = model.MicrosToUnits(w.AvailableMicros)
}

// Hold is a reservation placed against a wallet while a generation is in flight.
type Hold struct {
	ID           string `json:"id"`
	UserID       string `json:"user_id"`
	ModelID      string `json:"model_id"`
	AmountMicros int64  `json:"amount_micros"`
	CreatedAt    int64  `json:"created_at"`
	ExpiresAt    int64  `json:"expires_at"`
}

// Entry is one immutable row in wallet_ledger.
type Entry struct {
	ID             string  `json:"id"`
	UserID         string  `json:"user_id"`
	DeltaMicros    int64   `json:"delta_micros"`
	Delta          float64 `json:"delta"`
	BalanceAfter   int64   `json:"balance_after"`
	Balance        float64 `json:"balance"`
	Kind           string  `json:"kind"`
	RefType        string  `json:"ref_type,omitempty"`
	RefID          string  `json:"ref_id,omitempty"`
	Note           string  `json:"note,omitempty"`
	ActorID        string  `json:"actor_id,omitempty"`
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
	CreatedAt      int64   `json:"created_at"`
}

// EntryInput describes a credit, debit, refund, or manual adjustment.
type EntryInput struct {
	UserID         string
	DeltaMicros    int64
	Kind           string
	RefType        string
	RefID          string
	Note           string
	ActorID        string
	IdempotencyKey string
	// AllowNegative permits a debit (such as a chargeback refund or admin
	// clawback) to bring balance_micros below zero instead of failing.
	AllowNegative bool
}

type Store struct {
	db *database.DB
}

func NewStore(db *database.DB) *Store { return &Store{db: db} }

// Balance returns an account's wallet snapshot (zero balance when no wallet
// row has been created yet).
func (s *Store) Balance(ctx context.Context, q database.Queryer, userID string) (Wallet, error) {
	if q == nil {
		q = s.db
	}
	w := Wallet{UserID: userID}
	err := q.QueryRow(ctx,
		`SELECT balance_micros, reserved_micros, total_recharged, total_spent, updated_at
		 FROM wallets WHERE user_id = ?`, userID).
		Scan(&w.BalanceMicros, &w.ReservedMicros, &w.TotalRecharged, &w.TotalSpent, &w.UpdatedAt)
	if err != nil && !database.IsNotFound(err) {
		return Wallet{}, fmt.Errorf("wallet: read balance: %w", err)
	}
	w.fillDerived()
	return w, nil
}

// Apply atomically mutates an account's wallet balance and appends an immutable
// ledger row. When IdempotencyKey is non-empty and was already recorded, Apply
// returns the current wallet with duplicate=true and changes nothing.
//
// When q is non-nil, Apply participates in the caller's transaction so payment
// order fulfillment and wallet crediting commit or roll back together.
func (s *Store) Apply(ctx context.Context, q database.Queryer, in EntryInput) (Wallet, bool, error) {
	if in.UserID == "" || in.DeltaMicros == 0 || in.DeltaMicros == math.MinInt64 {
		return Wallet{}, false, ErrInvalidAmount
	}
	if in.Kind == "" {
		in.Kind = KindAdjust
	}
	var (
		out       Wallet
		duplicate bool
	)
	run := func(tx database.Queryer) error {
		// Lock the owner's user row first so concurrent mutations on one
		// account serialize across server processes on both SQLite and Postgres.
		if _, err := tx.Exec(ctx, `UPDATE users SET updated_at = updated_at WHERE id = ?`, in.UserID); err != nil {
			return fmt.Errorf("wallet: lock account: %w", err)
		}
		if key := strings.TrimSpace(in.IdempotencyKey); key != "" {
			var existing string
			err := tx.QueryRow(ctx, `SELECT id FROM wallet_ledger WHERE idempotency_key = ?`, key).Scan(&existing)
			if err == nil {
				duplicate = true
				var readErr error
				out, readErr = s.Balance(ctx, tx, in.UserID)
				return readErr
			}
			if !database.IsNotFound(err) {
				return fmt.Errorf("wallet: check idempotency: %w", err)
			}
		}

		now := time.Now().UnixMilli()
		if err := ensureWalletRow(ctx, tx, in.UserID, now); err != nil {
			return err
		}
		current, err := s.Balance(ctx, tx, in.UserID)
		if err != nil {
			return err
		}
		if (in.DeltaMicros > 0 && current.BalanceMicros > math.MaxInt64-in.DeltaMicros) ||
			(in.DeltaMicros < 0 && current.BalanceMicros < math.MinInt64-in.DeltaMicros) {
			return ErrInvalidAmount
		}
		nextBalance := current.BalanceMicros + in.DeltaMicros
		// Compare directly instead of subtracting so deeply negative balances
		// with positive reserved_micros cannot underflow int64 and wrap positive.
		if in.DeltaMicros < 0 && !in.AllowNegative && nextBalance < current.ReservedMicros {
			return ErrInsufficientBalance
		}

		rechargedDelta := int64(0)
		spentDelta := int64(0)
		if in.DeltaMicros > 0 && (in.Kind == KindTopUp || in.Kind == KindCoupon || in.Kind == KindCommission) {
			if current.TotalRecharged > math.MaxInt64-in.DeltaMicros {
				return ErrInvalidAmount
			}
			rechargedDelta = in.DeltaMicros
		} else if in.DeltaMicros < 0 && in.Kind == KindUsage {
			spent := -in.DeltaMicros
			if current.TotalSpent > math.MaxInt64-spent {
				return ErrInvalidAmount
			}
			spentDelta = spent
		}

		// Record the immutable ledger row before mutating the balance. When an
		// idempotency key is set, ON CONFLICT DO NOTHING handles cross-account
		// or concurrent races cleanly without aborting PostgreSQL transactions
		// or committing an unrecorded balance mutation.
		key := strings.TrimSpace(in.IdempotencyKey)
		if key != "" {
			res, err := tx.Exec(ctx,
				`INSERT INTO wallet_ledger
				 (id, user_id, delta_micros, balance_after, kind, ref_type, ref_id, note, actor_id, idempotency_key, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				 ON CONFLICT (idempotency_key) WHERE idempotency_key <> '' DO NOTHING`,
				id.New(), in.UserID, in.DeltaMicros, nextBalance, in.Kind,
				in.RefType, in.RefID, in.Note, in.ActorID, key, now)
			if err != nil {
				return fmt.Errorf("wallet: insert ledger: %w", err)
			}
			if affected, aerr := res.RowsAffected(); aerr != nil {
				return fmt.Errorf("wallet: insert ledger rows affected: %w", aerr)
			} else if affected == 0 {
				duplicate = true
				out = current
				return nil
			}
		} else {
			if _, err := tx.Exec(ctx,
				`INSERT INTO wallet_ledger
				 (id, user_id, delta_micros, balance_after, kind, ref_type, ref_id, note, actor_id, idempotency_key, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?)`,
				id.New(), in.UserID, in.DeltaMicros, nextBalance, in.Kind,
				in.RefType, in.RefID, in.Note, in.ActorID, now); err != nil {
				return fmt.Errorf("wallet: insert ledger: %w", err)
			}
		}

		if _, err := tx.Exec(ctx,
			`UPDATE wallets SET
			   balance_micros = ?,
			   total_recharged = total_recharged + ?,
			   total_spent = total_spent + ?,
			   updated_at = ?
			 WHERE user_id = ?`,
			nextBalance, rechargedDelta, spentDelta, now, in.UserID); err != nil {
			return fmt.Errorf("wallet: update balance: %w", err)
		}
		current.BalanceMicros = nextBalance
		current.TotalRecharged += rechargedDelta
		current.TotalSpent += spentDelta
		current.UpdatedAt = now
		current.fillDerived()
		out = current
		return nil
	}

	if q != nil {
		if err := run(q); err != nil {
			return Wallet{}, false, err
		}
		return out, duplicate, nil
	}
	if err := s.db.Tx(ctx, func(tx *database.Tx) error { return run(tx) }); err != nil {
		return Wallet{}, false, err
	}
	return out, duplicate, nil
}

// Credit adds positive micro-units to an account's wallet.
func (s *Store) Credit(ctx context.Context, q database.Queryer, in EntryInput) (Wallet, bool, error) {
	if in.DeltaMicros <= 0 {
		return Wallet{}, false, ErrInvalidAmount
	}
	if in.Kind == "" {
		in.Kind = KindTopUp
	}
	return s.Apply(ctx, q, in)
}

// Reserve places an atomic hold against the account's available wallet balance.
// When requirePositive is true and amountMicros == 0, it still verifies the
// wallet is not negative.
func (s *Store) Reserve(ctx context.Context, userID, modelID string, amountMicros int64) (Hold, error) {
	if amountMicros < 0 {
		return Hold{}, ErrInvalidAmount
	}
	now := time.Now()
	hold := Hold{
		ID:           id.New(),
		UserID:       userID,
		ModelID:      modelID,
		AmountMicros: amountMicros,
		CreatedAt:    now.UnixMilli(),
		ExpiresAt:    now.Add(DefaultHoldTTL).UnixMilli(),
	}
	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
			return fmt.Errorf("wallet: lock account: %w", err)
		}
		if err := ensureWalletRow(ctx, tx, userID, hold.CreatedAt); err != nil {
			return err
		}
		w, err := s.Balance(ctx, tx, userID)
		if err != nil {
			return err
		}
		if w.ReservedMicros > math.MaxInt64-amountMicros {
			return ErrInvalidAmount
		}
		if w.AvailableMicros < amountMicros || (amountMicros > 0 && w.AvailableMicros <= 0) {
			return ErrInsufficientBalance
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO wallet_holds (id, user_id, model_id, amount_micros, created_at, expires_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			hold.ID, hold.UserID, hold.ModelID, hold.AmountMicros, hold.CreatedAt, hold.ExpiresAt); err != nil {
			return fmt.Errorf("wallet: insert hold: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE wallets SET reserved_micros = reserved_micros + ?, updated_at = ? WHERE user_id = ?`,
			hold.AmountMicros, hold.CreatedAt, userID); err != nil {
			return fmt.Errorf("wallet: reserve: %w", err)
		}
		return nil
	})
	if err != nil {
		return Hold{}, err
	}
	return hold, nil
}

// Settle finalizes a wallet hold in one atomic transaction: deletes the hold,
// releases its reserved_micros, deducts actualMicros from balance_micros, and
// writes a wallet_ledger entry when actualMicros > 0. Safe to call concurrently
// with Release: whichever runs first consumes the hold row; if the hold was
// already released before Settle runs, Settle still charges actualMicros once
// via idempotency key refID so a completed turn is never free.
func (s *Store) Settle(ctx context.Context, userID, holdID string, actualMicros int64, refType, refID, note string) (int64, error) {
	if actualMicros < 0 {
		actualMicros = 0
	}
	var charged int64
	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
			return fmt.Errorf("wallet: lock account: %w", err)
		}
		now := time.Now().UnixMilli()
		if err := ensureWalletRow(ctx, tx, userID, now); err != nil {
			return err
		}

		// Idempotency guard per request/hold so Settle cannot double-charge.
		idemKey := ""
		if refID != "" {
			idemKey = "usage:" + refID
		} else if holdID != "" {
			idemKey = "hold:" + holdID
		}
		if idemKey != "" {
			var exists string
			if err := tx.QueryRow(ctx, `SELECT id FROM wallet_ledger WHERE idempotency_key = ?`, idemKey).Scan(&exists); err == nil {
				return nil
			} else if !database.IsNotFound(err) {
				return fmt.Errorf("wallet: check settle idempotency: %w", err)
			}
		}

		var holdAmount int64
		if holdID != "" {
			err := tx.QueryRow(ctx, `SELECT amount_micros FROM wallet_holds WHERE id = ? AND user_id = ?`, holdID, userID).Scan(&holdAmount)
			if err == nil {
				if _, err := tx.Exec(ctx, `DELETE FROM wallet_holds WHERE id = ? AND user_id = ?`, holdID, userID); err != nil {
					return fmt.Errorf("wallet: delete hold: %w", err)
				}
			} else if !database.IsNotFound(err) {
				return fmt.Errorf("wallet: read hold: %w", err)
			}
		}

		w, err := s.Balance(ctx, tx, userID)
		if err != nil {
			return err
		}
		if w.BalanceMicros < math.MinInt64+actualMicros || w.TotalSpent > math.MaxInt64-actualMicros {
			return ErrInvalidAmount
		}
		nextReserved := max(int64(0), w.ReservedMicros-holdAmount)
		nextBalance := w.BalanceMicros - actualMicros

		if _, err := tx.Exec(ctx,
			`UPDATE wallets SET
			   balance_micros = ?,
			   reserved_micros = ?,
			   total_spent = total_spent + ?,
			   updated_at = ?
			 WHERE user_id = ?`,
			nextBalance, nextReserved, actualMicros, now, userID); err != nil {
			return fmt.Errorf("wallet: settle balance: %w", err)
		}
		if actualMicros > 0 {
			if _, err := tx.Exec(ctx,
				`INSERT INTO wallet_ledger
				 (id, user_id, delta_micros, balance_after, kind, ref_type, ref_id, note, actor_id, idempotency_key, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
				id.New(), userID, -actualMicros, nextBalance, KindUsage, refType, refID, note, idemKey, now); err != nil {
				return fmt.Errorf("wallet: insert usage ledger: %w", err)
			}
		}
		charged = actualMicros
		return nil
	})
	return charged, err
}

// Release cancels an unsettled hold and gives its reserved_micros back.
// Idempotent: a hold already consumed by Settle or a prior Release is a no-op.
func (s *Store) Release(ctx context.Context, userID, holdID string) error {
	if holdID == "" {
		return nil
	}
	return s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
			return fmt.Errorf("wallet: lock account: %w", err)
		}
		var amount int64
		err := tx.QueryRow(ctx, `SELECT amount_micros FROM wallet_holds WHERE id = ? AND user_id = ?`, holdID, userID).Scan(&amount)
		if database.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("wallet: read hold: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM wallet_holds WHERE id = ? AND user_id = ?`, holdID, userID); err != nil {
			return fmt.Errorf("wallet: delete hold: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE wallets SET
			   reserved_micros = CASE WHEN reserved_micros - ? < 0 THEN 0 ELSE reserved_micros - ? END,
			   updated_at = ?
			 WHERE user_id = ?`,
			amount, amount, time.Now().UnixMilli(), userID); err != nil {
			return fmt.Errorf("wallet: release reserve: %w", err)
		}
		return nil
	})
}

// ReclaimExpiredHolds releases stale holds whose process crashed before
// settling or releasing them.
func (s *Store) ReclaimExpiredHolds(ctx context.Context) (int, error) {
	now := time.Now().UnixMilli()
	rows, err := s.db.Query(ctx, `SELECT id, user_id FROM wallet_holds WHERE expires_at < ? LIMIT 200`, now)
	if err != nil {
		return 0, fmt.Errorf("wallet: list expired holds: %w", err)
	}
	type pair struct{ id, userID string }
	var expired []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.id, &p.userID); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("wallet: scan expired hold: %w", err)
		}
		expired = append(expired, p)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	reclaimed := 0
	for _, p := range expired {
		if err := s.Release(ctx, p.userID, p.id); err != nil {
			return reclaimed, err
		}
		reclaimed++
	}
	return reclaimed, nil
}

// Ledger lists an account's wallet transactions, newest first.
func (s *Store) Ledger(ctx context.Context, userID string, limit, offset int) ([]Entry, int64, error) {
	if limit <= 0 || limit > MaxLedgerLimit {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM wallet_ledger WHERE user_id = ?`, userID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("wallet: count ledger: %w", err)
	}
	rows, err := s.db.Query(ctx,
		`SELECT id, user_id, delta_micros, balance_after, kind, ref_type, ref_id, note, actor_id, idempotency_key, created_at
		 FROM wallet_ledger WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		userID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("wallet: list ledger: %w", err)
	}
	defer rows.Close()

	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.UserID, &e.DeltaMicros, &e.BalanceAfter, &e.Kind,
			&e.RefType, &e.RefID, &e.Note, &e.ActorID, &e.IdempotencyKey, &e.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("wallet: scan ledger: %w", err)
		}
		e.Delta = model.MicrosToUnits(e.DeltaMicros)
		e.Balance = model.MicrosToUnits(e.BalanceAfter)
		out = append(out, e)
	}
	return out, total, rows.Err()
}

func ensureWalletRow(ctx context.Context, q database.Queryer, userID string, now int64) error {
	_, err := q.Exec(ctx,
		`INSERT INTO wallets (user_id, balance_micros, reserved_micros, total_recharged, total_spent, updated_at)
		 VALUES (?, 0, 0, 0, 0, ?)
		 ON CONFLICT (user_id) DO NOTHING`,
		userID, now)
	if err != nil {
		return fmt.Errorf("wallet: ensure row: %w", err)
	}
	return nil
}
