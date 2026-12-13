package commerce

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/notify"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/wallet"
)

const (
	PlanTopUp        = "topup"
	PlanSubscription = "subscription"
	PlanBundle       = "bundle"

	OrderPending   = "pending"
	OrderPaid      = "paid"
	OrderRefunded  = "refunded"
	OrderCancelled = "cancelled"

	GatewayStripe = "stripe"
	GatewayEpay   = "epay"
	GatewayCustom = "custom"
	GatewayManual = "manual"

	CouponWalletCredit = "wallet_credit"
	CouponGroupDays    = "group_days"

	// Upper bounds prevent int64 overflow in cents/micros/expiry arithmetic.
	maxCommercePriceCents   int64 = 100_000_000_000_000
	maxCommerceWalletMicros int64 = 1_000_000_000_000 * model.MicrosPerUnit
	maxCommerceGroupDays          = 36500
)

var (
	ErrNotFound         = errors.New("commerce: not found")
	ErrInvalidPlan      = errors.New("commerce: invalid plan")
	ErrInvalidOrder     = errors.New("commerce: invalid order")
	ErrOrderNotPending  = errors.New("commerce: order is not pending")
	ErrOrderNotPaid     = errors.New("commerce: order is not paid")
	ErrInvalidCoupon    = errors.New("commerce: coupon is invalid or expired")
	ErrCouponDuplicate  = errors.New("commerce: coupon already redeemed by this account")
	ErrCouponExhausted  = errors.New("commerce: coupon usage limit reached")
	ErrCouponCodeExists = errors.New("commerce: coupon code already exists")
)

type Plan struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Description  string  `json:"description"`
	Kind         string  `json:"kind"`
	PriceCents   int64   `json:"price_cents"`
	Price        float64 `json:"price"`
	WalletMicros int64   `json:"wallet_micros"`
	WalletCredit float64 `json:"wallet_credit"`
	GroupID      string  `json:"group_id"`
	GroupDays    int     `json:"group_days"`
	Enabled      bool    `json:"enabled"`
	SortOrder    int     `json:"sort_order"`
	CreatedAt    int64   `json:"created_at"`
	UpdatedAt    int64   `json:"updated_at"`
}

func (p *Plan) fillDerived() {
	p.Price = float64(p.PriceCents) / 100.0
	p.WalletCredit = model.MicrosToUnits(p.WalletMicros)
}

type Order struct {
	ID           string  `json:"id"`
	UserID       string  `json:"user_id"`
	Username     string  `json:"username,omitempty"`
	PlanID       string  `json:"plan_id"`
	PlanName     string  `json:"plan_name"`
	Gateway      string  `json:"gateway"`
	ExternalID   string  `json:"external_id"`
	Status       string  `json:"status"`
	AmountCents  int64   `json:"amount_cents"`
	Amount       float64 `json:"amount"`
	Currency     string  `json:"currency"`
	WalletMicros int64   `json:"wallet_micros"`
	WalletCredit float64 `json:"wallet_credit"`
	GroupID      string  `json:"group_id"`
	GroupDays    int     `json:"group_days"`
	CouponCode   string  `json:"coupon_code"`
	CheckoutURL  string  `json:"checkout_url"`
	Note         string  `json:"note"`
	PaidAt       int64   `json:"paid_at"`
	RefundedAt   int64   `json:"refunded_at"`
	CreatedAt    int64   `json:"created_at"`
	UpdatedAt    int64   `json:"updated_at"`
}

func (o *Order) fillDerived() {
	o.Amount = float64(o.AmountCents) / 100.0
	o.WalletCredit = model.MicrosToUnits(o.WalletMicros)
}

type Coupon struct {
	ID           string  `json:"id"`
	Code         string  `json:"code"`
	Kind         string  `json:"kind"`
	WalletMicros int64   `json:"wallet_micros"`
	WalletCredit float64 `json:"wallet_credit"`
	GroupID      string  `json:"group_id"`
	GroupDays    int     `json:"group_days"`
	MaxUses      int     `json:"max_uses"`
	UsedCount    int     `json:"used_count"`
	ExpiresAt    int64   `json:"expires_at"`
	Enabled      bool    `json:"enabled"`
	Note         string  `json:"note"`
	CreatedAt    int64   `json:"created_at"`
}

func (c *Coupon) fillDerived() {
	c.WalletCredit = model.MicrosToUnits(c.WalletMicros)
}

type RevenueStats struct {
	TotalOrders         int64   `json:"total_orders"`
	PaidOrders          int64   `json:"paid_orders"`
	PendingOrders       int64   `json:"pending_orders"`
	RefundedOrders      int64   `json:"refunded_orders"`
	RevenueCents        int64   `json:"revenue_cents"`
	Revenue             float64 `json:"revenue"`
	RefundedCents       int64   `json:"refunded_cents"`
	TotalCommissionMic  int64   `json:"total_commission_micros"`
	TotalCommissionUnit float64 `json:"total_commission"`
}

type Store struct {
	db       *database.DB
	wallet   *wallet.Store
	users    *user.Store
	groups   *group.Store
	settings *settings.Service
	notify   *notify.Store
}

func NewStore(db *database.DB, w *wallet.Store, users *user.Store, groups *group.Store, set *settings.Service, n *notify.Store) *Store {
	return &Store{db: db, wallet: w, users: users, groups: groups, settings: set, notify: n}
}

// --- plans -------------------------------------------------------------------

type PlanInput struct {
	Name         string
	Description  string
	Kind         string
	PriceCents   int64
	WalletMicros int64
	GroupID      string
	GroupDays    int
	Enabled      bool
	SortOrder    int
}

func normalizePlanKind(kind string) (string, error) {
	kind = strings.TrimSpace(strings.ToLower(kind))
	if kind == "" {
		kind = PlanTopUp
	}
	switch kind {
	case PlanTopUp, PlanSubscription, PlanBundle:
		return kind, nil
	default:
		return "", ErrInvalidPlan
	}
}

func (s *Store) CreatePlan(ctx context.Context, in PlanInput) (Plan, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 80 {
		return Plan{}, ErrInvalidPlan
	}
	kind, err := normalizePlanKind(in.Kind)
	if err != nil {
		return Plan{}, err
	}
	if in.PriceCents < 0 || in.PriceCents > maxCommercePriceCents ||
		in.WalletMicros < 0 || in.WalletMicros > maxCommerceWalletMicros ||
		in.GroupDays < 0 || in.GroupDays > maxCommerceGroupDays {
		return Plan{}, ErrInvalidPlan
	}
	if in.WalletMicros == 0 && (strings.TrimSpace(in.GroupID) == "" || in.GroupDays == 0) {
		return Plan{}, ErrInvalidPlan
	}
	if gid := strings.TrimSpace(in.GroupID); gid != "" && s.groups != nil {
		if _, err := s.groups.ByID(ctx, nil, gid); err != nil {
			return Plan{}, ErrInvalidPlan
		}
	}
	now := time.Now().UnixMilli()
	p := Plan{
		ID:           id.New(),
		Name:         name,
		Description:  strings.TrimSpace(in.Description),
		Kind:         kind,
		PriceCents:   in.PriceCents,
		WalletMicros: in.WalletMicros,
		GroupID:      strings.TrimSpace(in.GroupID),
		GroupDays:    in.GroupDays,
		Enabled:      in.Enabled,
		SortOrder:    in.SortOrder,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	_, err = s.db.Exec(ctx,
		`INSERT INTO commerce_plans
		 (id, name, description, kind, price_cents, wallet_micros, group_id, group_days, enabled, sort_order, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Description, p.Kind, p.PriceCents, p.WalletMicros, p.GroupID, p.GroupDays, p.Enabled, p.SortOrder, p.CreatedAt, p.UpdatedAt)
	if err != nil {
		return Plan{}, fmt.Errorf("commerce: create plan: %w", err)
	}
	p.fillDerived()
	return p, nil
}

type PlanUpdate struct {
	Name         *string
	Description  *string
	Kind         *string
	PriceCents   *int64
	WalletMicros *int64
	GroupID      *string
	GroupDays    *int
	Enabled      *bool
	SortOrder    *int
}

func (s *Store) UpdatePlan(ctx context.Context, planID string, in PlanUpdate) (Plan, error) {
	p, err := s.PlanByID(ctx, planID)
	if err != nil {
		return Plan{}, err
	}
	if in.Name != nil {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		p.Description = strings.TrimSpace(*in.Description)
	}
	if in.Kind != nil {
		kind, err := normalizePlanKind(*in.Kind)
		if err != nil {
			return Plan{}, err
		}
		p.Kind = kind
	}
	if in.PriceCents != nil {
		p.PriceCents = *in.PriceCents
	}
	if in.WalletMicros != nil {
		p.WalletMicros = *in.WalletMicros
	}
	if in.GroupID != nil {
		p.GroupID = strings.TrimSpace(*in.GroupID)
	}
	if in.GroupDays != nil {
		p.GroupDays = *in.GroupDays
	}
	if in.Enabled != nil {
		p.Enabled = *in.Enabled
	}
	if in.SortOrder != nil {
		p.SortOrder = *in.SortOrder
	}
	if p.Name == "" || len(p.Name) > 80 ||
		p.PriceCents < 0 || p.PriceCents > maxCommercePriceCents ||
		p.WalletMicros < 0 || p.WalletMicros > maxCommerceWalletMicros ||
		p.GroupDays < 0 || p.GroupDays > maxCommerceGroupDays {
		return Plan{}, ErrInvalidPlan
	}
	if p.WalletMicros == 0 && (p.GroupID == "" || p.GroupDays == 0) {
		return Plan{}, ErrInvalidPlan
	}
	if p.GroupID != "" && s.groups != nil {
		if _, err := s.groups.ByID(ctx, nil, p.GroupID); err != nil {
			return Plan{}, ErrInvalidPlan
		}
	}
	p.UpdatedAt = time.Now().UnixMilli()
	_, err = s.db.Exec(ctx,
		`UPDATE commerce_plans SET name = ?, description = ?, kind = ?, price_cents = ?, wallet_micros = ?,
		 group_id = ?, group_days = ?, enabled = ?, sort_order = ?, updated_at = ? WHERE id = ?`,
		p.Name, p.Description, p.Kind, p.PriceCents, p.WalletMicros, p.GroupID, p.GroupDays, p.Enabled, p.SortOrder, p.UpdatedAt, p.ID)
	if err != nil {
		return Plan{}, fmt.Errorf("commerce: update plan: %w", err)
	}
	p.fillDerived()
	return p, nil
}

func (s *Store) DeletePlan(ctx context.Context, planID string) error {
	res, err := s.db.Exec(ctx, `DELETE FROM commerce_plans WHERE id = ?`, planID)
	if err != nil {
		return fmt.Errorf("commerce: delete plan: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) PlanByID(ctx context.Context, planID string) (Plan, error) {
	var p Plan
	err := s.db.QueryRow(ctx,
		`SELECT id, name, description, kind, price_cents, wallet_micros, group_id, group_days, enabled, sort_order, created_at, updated_at
		 FROM commerce_plans WHERE id = ?`, planID).
		Scan(&p.ID, &p.Name, &p.Description, &p.Kind, &p.PriceCents, &p.WalletMicros, &p.GroupID, &p.GroupDays, &p.Enabled, &p.SortOrder, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if database.IsNotFound(err) {
			return Plan{}, ErrNotFound
		}
		return Plan{}, fmt.Errorf("commerce: read plan: %w", err)
	}
	p.fillDerived()
	return p, nil
}

func (s *Store) ListPlans(ctx context.Context, enabledOnly bool) ([]Plan, error) {
	query := `SELECT id, name, description, kind, price_cents, wallet_micros, group_id, group_days, enabled, sort_order, created_at, updated_at
		FROM commerce_plans`
	var args []any
	if enabledOnly {
		query += ` WHERE enabled = ?`
		args = append(args, true)
	}
	query += ` ORDER BY sort_order ASC, price_cents ASC, created_at ASC`
	rows, err := s.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("commerce: list plans: %w", err)
	}
	defer rows.Close()
	out := []Plan{}
	for rows.Next() {
		var p Plan
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Kind, &p.PriceCents, &p.WalletMicros, &p.GroupID, &p.GroupDays, &p.Enabled, &p.SortOrder, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("commerce: scan plan: %w", err)
		}
		p.fillDerived()
		out = append(out, p)
	}
	return out, rows.Err()
}

// --- orders ------------------------------------------------------------------

type OrderInput struct {
	UserID       string
	PlanID       string
	PlanName     string
	Gateway      string
	AmountCents  int64
	Currency     string
	WalletMicros int64
	GroupID      string
	GroupDays    int
	Note         string
}

func (s *Store) CreateOrder(ctx context.Context, in OrderInput) (Order, error) {
	if in.UserID == "" || in.AmountCents < 0 || in.WalletMicros < 0 || in.GroupDays < 0 {
		return Order{}, ErrInvalidOrder
	}
	if in.WalletMicros == 0 && (in.GroupID == "" || in.GroupDays == 0) {
		return Order{}, ErrInvalidOrder
	}
	gw := strings.TrimSpace(strings.ToLower(in.Gateway))
	switch gw {
	case GatewayStripe, GatewayEpay, GatewayCustom, GatewayManual:
	default:
		return Order{}, ErrInvalidOrder
	}
	currency := strings.TrimSpace(strings.ToUpper(in.Currency))
	if currency == "" {
		currency = "USD"
	}
	now := time.Now().UnixMilli()
	o := Order{
		ID:           id.New(),
		UserID:       in.UserID,
		PlanID:       in.PlanID,
		PlanName:     strings.TrimSpace(in.PlanName),
		Gateway:      gw,
		Status:       OrderPending,
		AmountCents:  in.AmountCents,
		Currency:     currency,
		WalletMicros: in.WalletMicros,
		GroupID:      strings.TrimSpace(in.GroupID),
		GroupDays:    in.GroupDays,
		Note:         strings.TrimSpace(in.Note),
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO commerce_orders
		 (id, user_id, plan_id, plan_name, gateway, external_id, status, amount_cents, currency,
		  wallet_micros, group_id, group_days, coupon_code, checkout_url, note, paid_at, refunded_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, '', '', ?, 0, 0, ?, ?)`,
		o.ID, o.UserID, o.PlanID, o.PlanName, o.Gateway, o.Status, o.AmountCents, o.Currency,
		o.WalletMicros, o.GroupID, o.GroupDays, o.Note, o.CreatedAt, o.UpdatedAt)
	if err != nil {
		return Order{}, fmt.Errorf("commerce: create order: %w", err)
	}
	o.fillDerived()
	return o, nil
}

func (s *Store) SetOrderCheckout(ctx context.Context, orderID, externalID, checkoutURL string) error {
	_, err := s.db.Exec(ctx,
		`UPDATE commerce_orders SET external_id = ?, checkout_url = ?, updated_at = ? WHERE id = ?`,
		externalID, checkoutURL, time.Now().UnixMilli(), orderID)
	return err
}

func (s *Store) CancelOrder(ctx context.Context, orderID string) error {
	_, err := s.db.Exec(ctx,
		`UPDATE commerce_orders SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		OrderCancelled, time.Now().UnixMilli(), orderID, OrderPending)
	return err
}

func (s *Store) OrderByID(ctx context.Context, orderID string) (Order, error) {
	return scanOrder(s.db.QueryRow(ctx,
		`SELECT o.id, o.user_id, COALESCE(u.username, ''), o.plan_id, o.plan_name, o.gateway, o.external_id,
		        o.status, o.amount_cents, o.currency, o.wallet_micros, o.group_id, o.group_days,
		        o.coupon_code, o.checkout_url, o.note, o.paid_at, o.refunded_at, o.created_at, o.updated_at
		 FROM commerce_orders o LEFT JOIN users u ON u.id = o.user_id WHERE o.id = ?`, orderID))
}

func (s *Store) ListOrders(ctx context.Context, userID, status string, limit, offset int) ([]Order, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	where := []string{"1 = 1"}
	args := []any{}
	if userID != "" {
		where = append(where, "o.user_id = ?")
		args = append(args, userID)
	}
	if status != "" {
		where = append(where, "o.status = ?")
		args = append(args, status)
	}
	clause := strings.Join(where, " AND ")
	var total int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM commerce_orders o WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("commerce: count orders: %w", err)
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(ctx,
		`SELECT o.id, o.user_id, COALESCE(u.username, ''), o.plan_id, o.plan_name, o.gateway, o.external_id,
		        o.status, o.amount_cents, o.currency, o.wallet_micros, o.group_id, o.group_days,
		        o.coupon_code, o.checkout_url, o.note, o.paid_at, o.refunded_at, o.created_at, o.updated_at
		 FROM commerce_orders o LEFT JOIN users u ON u.id = o.user_id
		 WHERE `+clause+` ORDER BY o.created_at DESC, o.id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("commerce: list orders: %w", err)
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, o)
	}
	return out, total, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanOrder(row scanner) (Order, error) {
	var o Order
	err := row.Scan(
		&o.ID, &o.UserID, &o.Username, &o.PlanID, &o.PlanName, &o.Gateway, &o.ExternalID,
		&o.Status, &o.AmountCents, &o.Currency, &o.WalletMicros, &o.GroupID, &o.GroupDays,
		&o.CouponCode, &o.CheckoutURL, &o.Note, &o.PaidAt, &o.RefundedAt, &o.CreatedAt, &o.UpdatedAt,
	)
	if err != nil {
		if database.IsNotFound(err) {
			return Order{}, ErrNotFound
		}
		return Order{}, fmt.Errorf("commerce: scan order: %w", err)
	}
	o.fillDerived()
	return o, nil
}

// FulfillOrder transitions a pending order to paid atomically, credits the
// user's wallet, extends group membership if included, and awards any
// configured affiliate commission to the inviter. Calling FulfillOrder twice
// for the same order is idempotent (duplicate=true, nil error).
func (s *Store) FulfillOrder(ctx context.Context, orderID, externalID, actorID string) (Order, bool, error) {
	var (
		out       Order
		duplicate bool
	)
	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE commerce_orders SET updated_at = updated_at WHERE id = ?`, orderID); err != nil {
			return fmt.Errorf("commerce: lock order: %w", err)
		}
		order, err := scanOrder(tx.QueryRow(ctx,
			`SELECT o.id, o.user_id, COALESCE(u.username, ''), o.plan_id, o.plan_name, o.gateway, o.external_id,
			        o.status, o.amount_cents, o.currency, o.wallet_micros, o.group_id, o.group_days,
			        o.coupon_code, o.checkout_url, o.note, o.paid_at, o.refunded_at, o.created_at, o.updated_at
			 FROM commerce_orders o LEFT JOIN users u ON u.id = o.user_id WHERE o.id = ?`, orderID))
		if err != nil {
			return err
		}
		if order.Status == OrderPaid {
			out = order
			duplicate = true
			return nil
		}
		if order.Status != OrderPending {
			return ErrOrderNotPending
		}

		now := time.Now().UnixMilli()
		ext := order.ExternalID
		if strings.TrimSpace(externalID) != "" {
			ext = strings.TrimSpace(externalID)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE commerce_orders SET status = ?, external_id = ?, paid_at = ?, updated_at = ? WHERE id = ?`,
			OrderPaid, ext, now, now, order.ID); err != nil {
			return fmt.Errorf("commerce: mark order paid: %w", err)
		}
		order.Status = OrderPaid
		order.ExternalID = ext
		order.PaidAt = now
		order.UpdatedAt = now

		if order.WalletMicros > 0 && s.wallet != nil {
			note := order.PlanName
			if note == "" {
				note = "Order " + order.ID
			}
			if _, _, err := s.wallet.Credit(ctx, tx, wallet.EntryInput{
				UserID:         order.UserID,
				DeltaMicros:    order.WalletMicros,
				Kind:           wallet.KindTopUp,
				RefType:        "commerce_order",
				RefID:          order.ID,
				Note:           note,
				ActorID:        actorID,
				IdempotencyKey: "commerce:order:" + order.ID,
			}); err != nil {
				return err
			}
		}

		if order.GroupID != "" && order.GroupDays > 0 {
			if err := s.extendGroupTx(ctx, tx, order.UserID, order.GroupID, order.GroupDays, now); err != nil {
				return err
			}
		}

		if err := s.awardCommissionTx(ctx, tx, order, now); err != nil {
			return err
		}

		out = order
		return nil
	})
	if err != nil {
		return Order{}, false, err
	}
	if !duplicate && s.notify != nil {
		_ = s.notify.Push(ctx, nil, notify.Notification{
			Audience: notify.AudienceUser,
			UserID:   out.UserID,
			Kind:     "commerce_order_paid",
			Link:     "/usage",
			Params: map[string]any{
				"order_id": out.ID,
				"plan":     out.PlanName,
				"amount":   out.Amount,
				"currency": out.Currency,
			},
		})
	}
	return out, duplicate, nil
}

// RefundOrder marks a paid order refunded, debits the credited wallet amount
// (allowing negative balance on clawback), deducts any granted group
// membership days, and claws back awarded affiliate commissions.
func (s *Store) RefundOrder(ctx context.Context, orderID, actorID, note string) (Order, error) {
	var out Order
	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE commerce_orders SET updated_at = updated_at WHERE id = ?`, orderID); err != nil {
			return fmt.Errorf("commerce: lock order for refund: %w", err)
		}
		order, err := scanOrder(tx.QueryRow(ctx,
			`SELECT o.id, o.user_id, COALESCE(u.username, ''), o.plan_id, o.plan_name, o.gateway, o.external_id,
			        o.status, o.amount_cents, o.currency, o.wallet_micros, o.group_id, o.group_days,
			        o.coupon_code, o.checkout_url, o.note, o.paid_at, o.refunded_at, o.created_at, o.updated_at
			 FROM commerce_orders o LEFT JOIN users u ON u.id = o.user_id WHERE o.id = ?`, orderID))
		if err != nil {
			return err
		}
		if order.Status != OrderPaid {
			return ErrOrderNotPaid
		}
		now := time.Now().UnixMilli()
		finalNote := strings.TrimSpace(note)
		if finalNote == "" {
			finalNote = order.Note
		}
		if _, err := tx.Exec(ctx,
			`UPDATE commerce_orders SET status = ?, note = ?, refunded_at = ?, updated_at = ? WHERE id = ?`,
			OrderRefunded, finalNote, now, now, order.ID); err != nil {
			return fmt.Errorf("commerce: mark order refunded: %w", err)
		}
		if order.WalletMicros > 0 && s.wallet != nil {
			if _, _, err := s.wallet.Apply(ctx, tx, wallet.EntryInput{
				UserID:         order.UserID,
				DeltaMicros:    -order.WalletMicros,
				Kind:           wallet.KindRefund,
				RefType:        "commerce_order",
				RefID:          order.ID,
				Note:           "Refund " + order.ID,
				ActorID:        actorID,
				IdempotencyKey: "commerce:refund:" + order.ID,
				AllowNegative:  true,
			}); err != nil {
				return err
			}
		}
		if order.GroupID != "" && order.GroupDays > 0 {
			if err := s.revokeGroupTx(ctx, tx, order.UserID, order.GroupID, order.GroupDays, now); err != nil {
				return err
			}
		}
		// Claw back any affiliate commission awarded when this order was paid
		// so refunding an order cannot be abused to farm inviter commissions.
		var inviterID string
		var commMicros int64
		if err := tx.QueryRow(ctx,
			`SELECT inviter_id, commission_micros FROM commerce_commissions WHERE order_id = ?`, order.ID).
			Scan(&inviterID, &commMicros); err == nil {
			if _, err := tx.Exec(ctx, `DELETE FROM commerce_commissions WHERE order_id = ?`, order.ID); err != nil {
				return fmt.Errorf("commerce: delete commission on refund: %w", err)
			}
			if commMicros > 0 && inviterID != "" && s.wallet != nil {
				if _, _, err := s.wallet.Apply(ctx, tx, wallet.EntryInput{
					UserID:         inviterID,
					DeltaMicros:    -commMicros,
					Kind:           wallet.KindRefund,
					RefType:        "commerce_order",
					RefID:          order.ID,
					Note:           "Commission clawback for refunded order " + order.ID,
					ActorID:        actorID,
					IdempotencyKey: "commerce:commission_refund:" + order.ID,
					AllowNegative:  true,
				}); err != nil {
					return err
				}
			}
		} else if !database.IsNotFound(err) {
			return fmt.Errorf("commerce: read commission for refund: %w", err)
		}
		order.Status = OrderRefunded
		order.Note = finalNote
		order.RefundedAt = now
		order.UpdatedAt = now
		out = order
		return nil
	})
	return out, err
}

func (s *Store) extendGroupTx(ctx context.Context, tx *database.Tx, userID, groupID string, days int, now int64) error {
	if _, err := tx.Exec(ctx, `UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
		return fmt.Errorf("commerce: lock user for group update: %w", err)
	}
	var currentGroup string
	var currentExpires sql.NullInt64
	if err := tx.QueryRow(ctx, `SELECT group_id, group_expires_at FROM users WHERE id = ?`, userID).
		Scan(&currentGroup, &currentExpires); err != nil {
		return fmt.Errorf("commerce: read user group: %w", err)
	}
	base := now
	if currentGroup == groupID && currentExpires.Valid && currentExpires.Int64 > now {
		base = currentExpires.Int64
	}
	nextExpires := base + int64(days)*24*int64(time.Hour/time.Millisecond)
	_, err := tx.Exec(ctx,
		`UPDATE users SET group_id = ?, group_expires_at = ?, updated_at = ? WHERE id = ?`,
		groupID, nextExpires, now, userID)
	if err != nil {
		return fmt.Errorf("commerce: update user group: %w", err)
	}
	return nil
}

// revokeGroupTx deducts days previously granted for groupID. If the user is no
// longer in groupID or holds a permanent membership (group_expires_at == 0),
// nothing is changed; if deducting days leaves no remaining time, the account
// returns to the default group with group_expires_at = 0.
func (s *Store) revokeGroupTx(ctx context.Context, tx *database.Tx, userID, groupID string, days int, now int64) error {
	if _, err := tx.Exec(ctx, `UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
		return fmt.Errorf("commerce: lock user for group revoke: %w", err)
	}
	var currentGroup string
	var currentExpires sql.NullInt64
	if err := tx.QueryRow(ctx, `SELECT group_id, group_expires_at FROM users WHERE id = ?`, userID).
		Scan(&currentGroup, &currentExpires); err != nil {
		if database.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("commerce: read user group for revoke: %w", err)
	}
	if currentGroup != groupID || !currentExpires.Valid || currentExpires.Int64 <= 0 {
		return nil
	}
	deduct := int64(days) * 24 * int64(time.Hour/time.Millisecond)
	remaining := currentExpires.Int64 - deduct
	if remaining > now {
		if _, err := tx.Exec(ctx,
			`UPDATE users SET group_expires_at = ?, updated_at = ? WHERE id = ?`,
			remaining, now, userID); err != nil {
			return fmt.Errorf("commerce: deduct user group expiry: %w", err)
		}
		return nil
	}
	defaultGroupID := ""
	if s.groups != nil {
		if def, err := s.groups.Default(ctx, tx); err == nil {
			defaultGroupID = def.ID
		}
	}
	if defaultGroupID != "" {
		if _, err := tx.Exec(ctx,
			`UPDATE users SET group_id = ?, group_expires_at = 0, updated_at = ? WHERE id = ?`,
			defaultGroupID, now, userID); err != nil {
			return fmt.Errorf("commerce: reset user to default group: %w", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET group_expires_at = ?, updated_at = ? WHERE id = ?`,
		now, now, userID); err != nil {
		return fmt.Errorf("commerce: expire user group: %w", err)
	}
	return nil
}

func (s *Store) awardCommissionTx(ctx context.Context, tx *database.Tx, order Order, now int64) error {
	if s.wallet == nil || s.settings == nil || order.WalletMicros <= 0 {
		return nil
	}
	rateStr := strings.TrimSpace(s.settings.Get(SettingAffiliateRatePct))
	rate, err := strconv.ParseFloat(rateStr, 64)
	if err != nil || rate <= 0 || rate > 100 {
		return nil
	}
	var inviterID string
	err = tx.QueryRow(ctx, `SELECT inviter_id FROM invite_uses WHERE user_id = ?`, order.UserID).Scan(&inviterID)
	if err != nil {
		if database.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("commerce: lookup inviter: %w", err)
	}
	if inviterID == "" || inviterID == order.UserID {
		return nil
	}
	commissionMicros := int64(math.Round(float64(order.WalletMicros) * (rate / 100.0)))
	if commissionMicros <= 0 {
		return nil
	}
	res, err := tx.Exec(ctx,
		`INSERT INTO commerce_commissions (id, order_id, inviter_id, invitee_id, commission_micros, rate_pct, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (order_id) DO NOTHING`,
		id.New(), order.ID, inviterID, order.UserID, commissionMicros, rate, now)
	if err != nil {
		return fmt.Errorf("commerce: insert commission: %w", err)
	}
	if affected, aerr := res.RowsAffected(); aerr != nil {
		return fmt.Errorf("commerce: insert commission rows: %w", aerr)
	} else if affected == 0 {
		return nil
	}
	_, _, err = s.wallet.Credit(ctx, tx, wallet.EntryInput{
		UserID:         inviterID,
		DeltaMicros:    commissionMicros,
		Kind:           wallet.KindCommission,
		RefType:        "commerce_order",
		RefID:          order.ID,
		Note:           fmt.Sprintf("Affiliate commission (%.1f%%)", rate),
		IdempotencyKey: "commerce:commission:" + order.ID,
	})
	return err
}

// --- coupons -----------------------------------------------------------------

type CouponInput struct {
	Code         string
	Kind         string
	WalletMicros int64
	GroupID      string
	GroupDays    int
	MaxUses      int
	ExpiresAt    int64
	Note         string
}

func (s *Store) CreateCoupon(ctx context.Context, in CouponInput) (Coupon, error) {
	code := strings.ToUpper(strings.TrimSpace(in.Code))
	if code == "" || len(code) > 48 {
		return Coupon{}, ErrInvalidCoupon
	}
	kind := strings.TrimSpace(strings.ToLower(in.Kind))
	if kind == "" {
		kind = CouponWalletCredit
	}
	if kind != CouponWalletCredit && kind != CouponGroupDays {
		return Coupon{}, ErrInvalidCoupon
	}
	if in.MaxUses <= 0 {
		in.MaxUses = 1
	}
	if in.WalletMicros < 0 || in.WalletMicros > maxCommerceWalletMicros ||
		in.GroupDays < 0 || in.GroupDays > maxCommerceGroupDays {
		return Coupon{}, ErrInvalidCoupon
	}
	if in.WalletMicros == 0 && (strings.TrimSpace(in.GroupID) == "" || in.GroupDays == 0) {
		return Coupon{}, ErrInvalidCoupon
	}
	if gid := strings.TrimSpace(in.GroupID); gid != "" && s.groups != nil {
		if _, err := s.groups.ByID(ctx, nil, gid); err != nil {
			return Coupon{}, ErrInvalidCoupon
		}
	}
	now := time.Now().UnixMilli()
	c := Coupon{
		ID:           id.New(),
		Code:         code,
		Kind:         kind,
		WalletMicros: in.WalletMicros,
		GroupID:      strings.TrimSpace(in.GroupID),
		GroupDays:    in.GroupDays,
		MaxUses:      in.MaxUses,
		ExpiresAt:    in.ExpiresAt,
		Enabled:      true,
		Note:         strings.TrimSpace(in.Note),
		CreatedAt:    now,
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO commerce_coupons
		 (id, code, kind, wallet_micros, group_id, group_days, max_uses, used_count, expires_at, enabled, note, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		c.ID, c.Code, c.Kind, c.WalletMicros, c.GroupID, c.GroupDays, c.MaxUses, c.ExpiresAt, c.Enabled, c.Note, c.CreatedAt)
	if err != nil {
		if database.IsUnique(err) {
			return Coupon{}, ErrCouponCodeExists
		}
		return Coupon{}, fmt.Errorf("commerce: create coupon: %w", err)
	}
	c.fillDerived()
	return c, nil
}

func (s *Store) ListCoupons(ctx context.Context, limit, offset int) ([]Coupon, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM commerce_coupons`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("commerce: count coupons: %w", err)
	}
	rows, err := s.db.Query(ctx,
		`SELECT id, code, kind, wallet_micros, group_id, group_days, max_uses, used_count, expires_at, enabled, note, created_at
		 FROM commerce_coupons ORDER BY created_at DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("commerce: list coupons: %w", err)
	}
	defer rows.Close()
	out := []Coupon{}
	for rows.Next() {
		var c Coupon
		if err := rows.Scan(&c.ID, &c.Code, &c.Kind, &c.WalletMicros, &c.GroupID, &c.GroupDays,
			&c.MaxUses, &c.UsedCount, &c.ExpiresAt, &c.Enabled, &c.Note, &c.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("commerce: scan coupon: %w", err)
		}
		c.fillDerived()
		out = append(out, c)
	}
	return out, total, rows.Err()
}

func (s *Store) DeleteCoupon(ctx context.Context, couponID string) error {
	res, err := s.db.Exec(ctx, `DELETE FROM commerce_coupons WHERE id = ?`, couponID)
	if err != nil {
		return fmt.Errorf("commerce: delete coupon: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RedeemCoupon(ctx context.Context, userID, rawCode string) (Coupon, error) {
	code := strings.ToUpper(strings.TrimSpace(rawCode))
	if code == "" {
		return Coupon{}, ErrInvalidCoupon
	}
	var out Coupon
	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		// Lock coupon row before reading remaining uses to stop concurrent over-redemption.
		if _, err := tx.Exec(ctx, `UPDATE commerce_coupons SET used_count = used_count WHERE code = ?`, code); err != nil {
			return fmt.Errorf("commerce: lock coupon: %w", err)
		}
		var c Coupon
		err := tx.QueryRow(ctx,
			`SELECT id, code, kind, wallet_micros, group_id, group_days, max_uses, used_count, expires_at, enabled, note, created_at
			 FROM commerce_coupons WHERE code = ?`, code).
			Scan(&c.ID, &c.Code, &c.Kind, &c.WalletMicros, &c.GroupID, &c.GroupDays,
				&c.MaxUses, &c.UsedCount, &c.ExpiresAt, &c.Enabled, &c.Note, &c.CreatedAt)
		if err != nil {
			if database.IsNotFound(err) {
				return ErrInvalidCoupon
			}
			return fmt.Errorf("commerce: read coupon: %w", err)
		}
		now := time.Now().UnixMilli()
		if !c.Enabled || (c.ExpiresAt > 0 && c.ExpiresAt <= now) {
			return ErrInvalidCoupon
		}
		if c.UsedCount >= c.MaxUses {
			return ErrCouponExhausted
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO commerce_coupon_redemptions (id, coupon_id, user_id, created_at) VALUES (?, ?, ?, ?)`,
			id.New(), c.ID, userID, now); err != nil {
			if database.IsUnique(err) {
				return ErrCouponDuplicate
			}
			return fmt.Errorf("commerce: record coupon redemption: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE commerce_coupons SET used_count = used_count + 1 WHERE id = ?`, c.ID); err != nil {
			return fmt.Errorf("commerce: increment coupon count: %w", err)
		}
		c.UsedCount++
		if c.WalletMicros > 0 && s.wallet != nil {
			if _, _, err := s.wallet.Credit(ctx, tx, wallet.EntryInput{
				UserID:         userID,
				DeltaMicros:    c.WalletMicros,
				Kind:           wallet.KindCoupon,
				RefType:        "commerce_coupon",
				RefID:          c.ID,
				Note:           "Coupon " + c.Code,
				IdempotencyKey: "commerce:coupon:" + c.ID + ":" + userID,
			}); err != nil {
				return err
			}
		}
		if c.GroupID != "" && c.GroupDays > 0 {
			if err := s.extendGroupTx(ctx, tx, userID, c.GroupID, c.GroupDays, now); err != nil {
				return err
			}
		}
		c.fillDerived()
		out = c
		return nil
	})
	return out, err
}

func (s *Store) Stats(ctx context.Context) (RevenueStats, error) {
	var st RevenueStats
	err := s.db.QueryRow(ctx,
		`SELECT COUNT(*),
		        COALESCE(SUM(CASE WHEN status = 'paid' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'pending' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'refunded' THEN 1 ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'paid' THEN amount_cents ELSE 0 END), 0),
		        COALESCE(SUM(CASE WHEN status = 'refunded' THEN amount_cents ELSE 0 END), 0)
		 FROM commerce_orders`).
		Scan(&st.TotalOrders, &st.PaidOrders, &st.PendingOrders, &st.RefundedOrders, &st.RevenueCents, &st.RefundedCents)
	if err != nil {
		return RevenueStats{}, fmt.Errorf("commerce: stats orders: %w", err)
	}
	if err := s.db.QueryRow(ctx,
		`SELECT COALESCE(SUM(commission_micros), 0) FROM commerce_commissions`).
		Scan(&st.TotalCommissionMic); err != nil {
		return RevenueStats{}, fmt.Errorf("commerce: stats commissions: %w", err)
	}
	st.Revenue = float64(st.RevenueCents) / 100.0
	st.TotalCommissionUnit = model.MicrosToUnits(st.TotalCommissionMic)
	return st, nil
}
