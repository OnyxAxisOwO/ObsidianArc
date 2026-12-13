package admin

import (
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/wallet"
)

const (
	maxWalletNoteChars = 200
	// Bounds one wallet adjustment well inside signed int64 range (1 trillion
	// units = 1e18 micros vs math.MaxInt64 ≈ 9.22e18) so float64-to-int64
	// conversion can never overflow or wrap negative.
	maxWalletDeltaUnits  = 1_000_000_000_000.0
	maxWalletDeltaMicros = 1_000_000_000_000 * model.MicrosPerUnit
)

type walletAdjustRequest struct {
	DeltaMicros   *int64   `json:"delta_micros"`
	Delta         *float64 `json:"delta"`
	Note          string   `json:"note"`
	AllowNegative bool     `json:"allow_negative"`
}

func (h *Handlers) userWallet(w http.ResponseWriter, r *http.Request) error {
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := h.authoriseSessionAction(r, userID); err != nil {
		return err
	}
	balance, err := h.Wallet.Balance(r.Context(), nil, userID)
	if err != nil {
		return httpx.Internal(err)
	}
	limit := intParam(r.URL.Query().Get("limit"), 50)
	offset := intParam(r.URL.Query().Get("offset"), 0)
	entries, total, err := h.Wallet.Ledger(r.Context(), userID, limit, offset)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"wallet":  balance,
		"entries": entries,
		"total":   total,
	})
}

func (h *Handlers) adjustUserWallet(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := h.authoriseSessionAction(r, userID); err != nil {
		return err
	}

	var body walletAdjustRequest
	if err := httpx.DecodeJSON(w, r, &body, 8*1024); err != nil {
		return err
	}

	var deltaMicros int64
	switch {
	case body.DeltaMicros != nil:
		if *body.DeltaMicros > maxWalletDeltaMicros || *body.DeltaMicros < -maxWalletDeltaMicros {
			return httpx.BadRequestCode("invalid_amount", "Amount is out of range.")
		}
		deltaMicros = *body.DeltaMicros
	case body.Delta != nil:
		if math.IsNaN(*body.Delta) || math.IsInf(*body.Delta, 0) || math.Abs(*body.Delta) > maxWalletDeltaUnits {
			return httpx.BadRequestCode("invalid_amount", "Amount must be a finite non-zero number within allowed bounds.")
		}
		deltaMicros = int64(math.Round(*body.Delta * float64(model.MicrosPerUnit)))
	default:
		return httpx.BadRequestCode("invalid_amount", "Amount must be a non-zero number.")
	}
	if deltaMicros == 0 {
		return httpx.BadRequestCode("invalid_amount", "Amount must be a non-zero number.")
	}

	note := strings.TrimSpace(body.Note)
	if utf8.RuneCountInString(note) > maxWalletNoteChars {
		return httpx.BadRequestCode("note_too_long", "Note must be %d characters or fewer.", maxWalletNoteChars)
	}

	updated, _, err := h.Wallet.Apply(r.Context(), nil, wallet.EntryInput{
		UserID:        userID,
		DeltaMicros:   deltaMicros,
		Kind:          wallet.KindAdjust,
		RefType:       "admin",
		RefID:         actor.ID,
		Note:          note,
		ActorID:       actor.ID,
		AllowNegative: body.AllowNegative,
	})
	if err != nil {
		if errors.Is(err, wallet.ErrInsufficientBalance) {
			return httpx.Conflict("insufficient_balance", "Wallet balance is insufficient for this deduction.")
		}
		if errors.Is(err, wallet.ErrInvalidAmount) {
			return httpx.BadRequestCode("invalid_amount", "Amount must be a non-zero number.")
		}
		return httpx.Internal(err)
	}

	slog.InfoContext(r.Context(), "administrator adjusted user wallet",
		"actor", actor.ID, "target", userID, "delta_micros", deltaMicros)
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"wallet": updated})
}
