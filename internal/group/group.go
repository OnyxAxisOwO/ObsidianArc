// Package group owns user groups: the unit an administrator uses to say
// which models a set of people may reach and what quota they share.
//
// Nothing here is hard-coded. There is no Free or Pro in the source; an
// instance starts with one group called Default and an administrator makes
// whatever others they need.
package group

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/text"
)

// BillingMode controls how rolling quota windows and prepaid wallet balances
// interact for members of a group.
type BillingMode string

const (
	BillingQuotaOnly       BillingMode = "quota_only"
	BillingWalletOnly      BillingMode = "wallet_only"
	BillingQuotaThenWallet BillingMode = "quota_then_wallet"
	BillingWalletThenQuota BillingMode = "wallet_then_quota"
)

func (m BillingMode) Valid() bool {
	switch m {
	case BillingQuotaOnly, BillingWalletOnly, BillingQuotaThenWallet, BillingWalletThenQuota:
		return true
	}
	return false
}

type Group struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// New accounts join this group. Exactly one row carries it.
	IsDefault bool `json:"is_default"`
	// "every enabled model", so adding a model does not mean revisiting every
	// group that should obviously have it.
	AllowAllModels bool `json:"allow_all_models"`
	// Whether members may reach the instance over the API rather than the
	// browser. Meaningless while the operator has the API switched off
	// instance-wide; this narrows that switch, it does not stand in for it.
	APIAccess bool `json:"api_access"`
	// Whether members may switch on the timing line under an answer. It gates
	// the switch, not the measurement: the figures are recorded either way,
	// because the usage ledger is built from them.
	AllowStats bool `json:"allow_stats"`
	// Whether members may delete their own conversations. Off is for an
	// instance that has to be able to answer for what was said on it.
	AllowDeleteConversations bool `json:"allow_delete_conversations"`
	// Whether members may open the terminal. It holds back the surface, not
	// what is behind it: every command a member runs is a request to an
	// endpoint their own screens already reach, and is checked there.
	AllowTerminal bool `json:"allow_terminal"`
	// Whether members of this group see their group expiry date in the usage panel.
	ShowExpiry bool `json:"show_expiry"`
	// How this group combines rolling subscription quotas and prepaid wallet funds.
	BillingMode BillingMode `json:"billing_mode"`
	// Multiplier applied on top of model pricing for members of this group (1.0 = standard).
	BillingMultiplier float64 `json:"billing_multiplier"`
	SortOrder         int     `json:"sort_order"`
	CreatedAt         int64   `json:"created_at"`
	UpdatedAt         int64   `json:"updated_at"`
}

var (
	ErrNotFound           = errors.New("group: not found")
	ErrNameTaken          = errors.New("group: a group with that name already exists")
	ErrInvalidName        = fmt.Errorf("group: name must be 1-%d characters", MaxNameChars)
	ErrDeleteLast         = errors.New("group: the last group cannot be deleted")
	ErrDeleteDefault      = errors.New("group: the default group cannot be deleted; make another group the default first")
	ErrUnsetDefault       = errors.New("group: the default group cannot be cleared; make another group the default instead")
	ErrInvalidBillingMode = errors.New("group: unknown billing mode")
)

const (
	MaxNameChars        = 40
	MaxDescriptionChars = 200
)

const columns = `id, name, description, is_default, allow_all_models, api_access,
	allow_stats, allow_delete_conversations, allow_terminal, show_expiry,
	billing_mode, billing_multiplier, sort_order, created_at, updated_at`

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

type CreateInput struct {
	Name           string
	Description    string
	IsDefault      bool
	AllowAllModels bool
	// Whether members may reach the instance over the API. The column
	// defaults to true so that existing groups keep working when the
	// instance-wide switch is turned on; a group created through this struct
	// says so explicitly, and the admin form ticks the box by default to
	// match.
	APIAccess bool
	// Both default to true on the column, so a group created by an older
	// path keeps every capability. A group created through this struct says
	// what it means, and the admin form ticks both to match.
	AllowStats               bool
	AllowDeleteConversations bool
	AllowTerminal            bool
	ShowExpiry               bool
	BillingMode              BillingMode
	BillingMultiplier        float64
	SortOrder                int
}

func (s *Store) Create(ctx context.Context, q database.Queryer, in CreateInput) (Group, error) {
	if q == nil {
		// Making a default is two statements, and run alone each autocommits.
		// Two such creates can then each clear the other's default and leave
		// none. The admin path takes the instance lock and passes its own
		// transaction; a standalone caller gets the same lock and transaction.
		if in.IsDefault {
			var record Group
			err := s.db.Tx(ctx, func(tx *database.Tx) error {
				if err := settings.Lock(ctx, tx); err != nil {
					return err
				}
				var err error
				record, err = s.Create(ctx, tx, in)
				return err
			})
			return record, err
		}
		q = s.db
	}
	name, err := checkName(in.Name)
	if err != nil {
		return Group{}, err
	}

	billingMode := in.BillingMode
	if billingMode == "" {
		billingMode = BillingQuotaThenWallet
	}
	if !billingMode.Valid() {
		return Group{}, ErrInvalidBillingMode
	}
	billingMult := in.BillingMultiplier
	if billingMult == 0 {
		billingMult = 1
	}
	billingMult = clampBillingMultiplier(billingMult)

	now := time.Now().UnixMilli()
	record := Group{
		ID:             id.New(),
		Name:           name,
		Description:    text.TrimAndTruncate(in.Description, MaxDescriptionChars),
		IsDefault:      in.IsDefault,
		AllowAllModels: in.AllowAllModels,
		APIAccess:      in.APIAccess,

		AllowStats:               in.AllowStats,
		AllowDeleteConversations: in.AllowDeleteConversations,
		AllowTerminal:            in.AllowTerminal,
		ShowExpiry:               in.ShowExpiry,
		BillingMode:              billingMode,
		BillingMultiplier:        billingMult,

		SortOrder: in.SortOrder,
		CreatedAt: now,
		UpdatedAt: now,
	}

	_, err = q.Exec(ctx, `INSERT INTO user_groups (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID, record.Name, record.Description, record.IsDefault, record.AllowAllModels,
		record.APIAccess, record.AllowStats, record.AllowDeleteConversations, record.AllowTerminal, record.ShowExpiry,
		record.BillingMode, record.BillingMultiplier, record.SortOrder, record.CreatedAt, record.UpdatedAt)
	if err != nil {
		if database.IsUnique(err) {
			return Group{}, ErrNameTaken
		}
		return Group{}, fmt.Errorf("group: create: %w", err)
	}
	if record.IsDefault {
		if err := s.clearOtherDefaults(ctx, q, record.ID); err != nil {
			return Group{}, err
		}
	}
	return record, nil
}

func (s *Store) ByID(ctx context.Context, q database.Queryer, groupID string) (Group, error) {
	if q == nil {
		q = s.db
	}
	return scan(q.QueryRow(ctx, `SELECT `+columns+` FROM user_groups WHERE id = ?`, groupID))
}

// Default is the group a new registration lands in. It is also the fallback
// for a user whose group was deleted out from under them.
func (s *Store) Default(ctx context.Context, q database.Queryer) (Group, error) {
	if q == nil {
		q = s.db
	}
	record, err := scan(q.QueryRow(ctx,
		`SELECT `+columns+` FROM user_groups WHERE is_default = ? ORDER BY sort_order, id LIMIT 1`, true))
	if err == nil || !errors.Is(err, ErrNotFound) {
		return record, err
	}
	// No group is marked default (an administrator unset it, or an old
	// database). Falling back to the first group beats refusing to register.
	return scan(q.QueryRow(ctx, `SELECT `+columns+` FROM user_groups ORDER BY sort_order, id LIMIT 1`))
}

func (s *Store) List(ctx context.Context, q database.Queryer) ([]Group, error) {
	if q == nil {
		q = s.db
	}
	rows, err := q.Query(ctx, `SELECT `+columns+` FROM user_groups ORDER BY sort_order, name`)
	if err != nil {
		return nil, fmt.Errorf("group: list: %w", err)
	}
	defer rows.Close()

	out := []Group{}
	for rows.Next() {
		record, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (s *Store) Count(ctx context.Context, q database.Queryer) (int, error) {
	if q == nil {
		q = s.db
	}
	var count int
	if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM user_groups`).Scan(&count); err != nil {
		return 0, fmt.Errorf("group: count: %w", err)
	}
	return count, nil
}

type Update struct {
	Name                     *string
	Description              *string
	IsDefault                *bool
	AllowAllModels           *bool
	APIAccess                *bool
	AllowStats               *bool
	AllowDeleteConversations *bool
	AllowTerminal            *bool
	ShowExpiry               *bool
	BillingMode              *BillingMode
	BillingMultiplier        *float64
	SortOrder                *int
}

func (s *Store) Update(ctx context.Context, q database.Queryer, groupID string, in Update) (Group, error) {
	if q == nil {
		// Moving or clearing the default is a check and then a write, and run
		// alone each statement autocommits. Two standalone updates can clear
		// each other's new default and leave none. A clear that found its group
		// not the default can also land after a concurrent make-default of that
		// group and undo it, so clearing is locked too, not only moving. The
		// instance lock and a single transaction close both windows, as they do
		// for Create.
		if in.IsDefault != nil {
			var record Group
			err := s.db.Tx(ctx, func(tx *database.Tx) error {
				if err := settings.Lock(ctx, tx); err != nil {
					return err
				}
				var err error
				record, err = s.Update(ctx, tx, groupID, in)
				return err
			})
			return record, err
		}
		q = s.db
	}
	sets := []string{}
	args := []any{}

	if in.Name != nil {
		name, err := checkName(*in.Name)
		if err != nil {
			return Group{}, err
		}
		sets = append(sets, "name = ?")
		args = append(args, name)
	}
	if in.Description != nil {
		sets = append(sets, "description = ?")
		args = append(args, text.TrimAndTruncate(*in.Description, MaxDescriptionChars))
	}
	if in.IsDefault != nil {
		sets = append(sets, "is_default = ?")
		args = append(args, *in.IsDefault)
	}
	if in.AllowAllModels != nil {
		sets = append(sets, "allow_all_models = ?")
		args = append(args, *in.AllowAllModels)
	}
	if in.APIAccess != nil {
		sets = append(sets, "api_access = ?")
		args = append(args, *in.APIAccess)
	}
	if in.AllowStats != nil {
		sets = append(sets, "allow_stats = ?")
		args = append(args, *in.AllowStats)
	}
	if in.AllowDeleteConversations != nil {
		sets = append(sets, "allow_delete_conversations = ?")
		args = append(args, *in.AllowDeleteConversations)
	}
	if in.AllowTerminal != nil {
		sets = append(sets, "allow_terminal = ?")
		args = append(args, *in.AllowTerminal)
	}
	if in.ShowExpiry != nil {
		sets = append(sets, "show_expiry = ?")
		args = append(args, *in.ShowExpiry)
	}
	if in.BillingMode != nil {
		mode := *in.BillingMode
		if mode == "" {
			mode = BillingQuotaThenWallet
		}
		if !mode.Valid() {
			return Group{}, ErrInvalidBillingMode
		}
		sets = append(sets, "billing_mode = ?")
		args = append(args, mode)
	}
	if in.BillingMultiplier != nil {
		sets = append(sets, "billing_multiplier = ?")
		args = append(args, clampBillingMultiplier(*in.BillingMultiplier))
	}
	if in.SortOrder != nil {
		sets = append(sets, "sort_order = ?")
		args = append(args, *in.SortOrder)
	}
	if len(sets) == 0 {
		return s.ByID(ctx, q, groupID)
	}
	// Exactly one default is the invariant. Clearing the default without
	// naming another leaves none, which Default would then paper over by
	// picking the first group. Refused here, so the only way to move the
	// default is to make another group the default, which clears this one.
	if in.IsDefault != nil && !*in.IsDefault {
		current, err := s.ByID(ctx, q, groupID)
		if err != nil {
			return Group{}, err
		}
		if current.IsDefault {
			return Group{}, ErrUnsetDefault
		}
	}

	sets = append(sets, "updated_at = ?")
	args = append(args, time.Now().UnixMilli(), groupID)

	result, err := q.Exec(ctx, `UPDATE user_groups SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		if database.IsUnique(err) {
			return Group{}, ErrNameTaken
		}
		return Group{}, fmt.Errorf("group: update: %w", err)
	}
	// A group deleted between the caller's read and this write matches no row.
	// Refusing here keeps the default-clear below from unsetting the real
	// default on behalf of a group that is not there.
	if affected, err := result.RowsAffected(); err != nil {
		return Group{}, fmt.Errorf("group: update: %w", err)
	} else if affected == 0 {
		return Group{}, ErrNotFound
	}
	if in.IsDefault != nil && *in.IsDefault {
		if err := s.clearOtherDefaults(ctx, q, groupID); err != nil {
			return Group{}, err
		}
	}
	return s.ByID(ctx, q, groupID)
}

func (s *Store) Delete(ctx context.Context, q database.Queryer, groupID string) error {
	if q == nil {
		q = s.db
	}
	result, err := q.Exec(ctx, `DELETE FROM user_groups WHERE id = ?`, groupID)
	if err != nil {
		return fmt.Errorf("group: delete: %w", err)
	}
	// A delete that matched nothing is a group that was already gone, and the
	// caller's check was made against a row that no longer exists.
	if removed, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("group: delete: %w", err)
	} else if removed == 0 {
		return ErrNotFound
	}
	return nil
}

// Exactly one default is an invariant maintained here rather than by a
// constraint, because switching which group is default is a two-row change
// and a partial unique index would reject the intermediate state.
func (s *Store) clearOtherDefaults(ctx context.Context, q database.Queryer, keep string) error {
	_, err := q.Exec(ctx, `UPDATE user_groups SET is_default = ?, updated_at = ? WHERE id <> ? AND is_default = ?`,
		false, time.Now().UnixMilli(), keep, true)
	if err != nil {
		return fmt.Errorf("group: clear defaults: %w", err)
	}
	return nil
}

type rowScanner = database.RowScanner

func scan(row rowScanner) (Group, error) {
	var record Group
	err := row.Scan(&record.ID, &record.Name, &record.Description, &record.IsDefault,
		&record.AllowAllModels, &record.APIAccess, &record.AllowStats,
		&record.AllowDeleteConversations, &record.AllowTerminal, &record.ShowExpiry,
		&record.BillingMode, &record.BillingMultiplier, &record.SortOrder, &record.CreatedAt, &record.UpdatedAt)
	if err != nil {
		if database.IsNotFound(err) {
			return Group{}, ErrNotFound
		}
		return Group{}, fmt.Errorf("group: scan: %w", err)
	}
	if record.BillingMode == "" {
		record.BillingMode = BillingQuotaThenWallet
	}
	if record.BillingMultiplier <= 0 {
		record.BillingMultiplier = 1
	}
	return record, nil
}

func clampBillingMultiplier(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 1
	}
	if v > 1000 {
		return 1000
	}
	return v
}

func checkName(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	length := utf8.RuneCountInString(trimmed)
	if length == 0 || length > MaxNameChars {
		return "", ErrInvalidName
	}
	return trimmed, nil
}
