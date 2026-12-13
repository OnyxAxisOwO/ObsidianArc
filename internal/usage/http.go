package usage

import (
	"net/http"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
)

// Handlers serves a user their own consumption: what they have spent in
// total, and the turns that spent it.
//
// Everything administrative — anyone else's rows, the instance-wide
// aggregates, the breakdowns by provider — lives in internal/admin. This file
// answers one question for one account, and the account is the one holding
// the session.

type Handlers struct{ store *Store }

func NewHandlers(store *Store) *Handlers { return &Handlers{store: store} }

func (h *Handlers) Routes(mux *http.ServeMux) {
	mux.Handle("GET /api/usage/me/history", auth.RequireUser(httpx.Wrap(h.history)))
}

// Public is one turn as its own author may read it.
//
// Deliberately narrower than Record. That carries the provider's name and the
// upstream model id, and neither is anything a user is told: which company
// serves an answer is the operator's business, and the model id names the
// wiring rather than the choice. A field that is not in this struct cannot be
// leaked by a screen that forgets to strip it.
type Public struct {
	ID                  string  `json:"id"`
	ModelName           string  `json:"model_name"`
	ConversationID      string  `json:"conversation_id,omitempty"`
	InputTokens         int     `json:"input_tokens"`
	OutputTokens        int     `json:"output_tokens"`
	ReasoningTokens     int     `json:"reasoning_tokens"`
	CacheReadTokens     int     `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int     `json:"cache_creation_tokens,omitempty"`
	TotalTokens         int     `json:"total_tokens"`
	Credits             float64 `json:"credits"`
	CostMicros          int64   `json:"cost_micros,omitempty"`
	BillingSource       string  `json:"billing_source,omitempty"`
	Estimated           bool    `json:"estimated,omitempty"`
	Status              Status  `json:"status"`
	ErrorCode           string  `json:"error_code,omitempty"`
	StartedAt           int64   `json:"started_at"`
	FinishedAt          int64   `json:"finished_at"`
}

func toPublic(record Record) Public {
	return Public{
		ID:                  record.ID,
		ModelName:           record.ModelName,
		ConversationID:      record.ConversationID,
		InputTokens:         record.InputTokens,
		OutputTokens:        record.OutputTokens,
		ReasoningTokens:     record.ReasoningTokens,
		CacheReadTokens:     record.CacheReadTokens,
		CacheCreationTokens: record.CacheCreationTokens,
		TotalTokens:         record.TotalTokens,
		Credits:             record.Credits,
		CostMicros:          record.CostMicros,
		BillingSource:       record.BillingSource,
		Estimated:           record.Estimated,
		Status:              record.Status,
		ErrorCode:           record.ErrorCode,
		StartedAt:           record.StartedAt,
		FinishedAt:          record.FinishedAt,
	}
}

func (h *Handlers) history(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	// The filter is built here rather than read from the query. The one field
	// that decides whose rows these are must not be something a caller can
	// send, so there is no code path where it could be.
	limit, offset := httpx.HistoryPage(r)

	// Both queries run on every visit to this page, and any signed-in account can
	// ask for it as often as it likes. The totals come from the hourly rollup and
	// the list from the ledger; they share the cap the analytics pages take, or a
	// burst of them would starve the connections chat turns need.
	release, err := httpx.AcquireAggregationSlot(r.Context())
	if err != nil {
		return err
	}
	defer release()

	totals, err := h.store.Totals(r.Context(), Filter{UserID: account.ID})
	if err != nil {
		return httpx.Internal(err)
	}
	records, err := h.store.Recent(r.Context(), Filter{UserID: account.ID, Limit: limit, Offset: offset})
	if err != nil {
		return httpx.Internal(err)
	}

	turns := make([]Public, 0, len(records))
	for _, record := range records {
		turns = append(turns, toPublic(record))
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"totals": totals,
		"turns":  turns,
	})
}
