package wallet

import (
	"net/http"
	"strconv"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
)

type Handlers struct {
	store *Store
}

func NewHandlers(store *Store) *Handlers {
	return &Handlers{store: store}
}

func (h *Handlers) Routes(mux *http.ServeMux) {
	mux.Handle("GET /api/wallet", auth.RequireUser(httpx.Wrap(h.balance)))
	mux.Handle("GET /api/wallet/ledger", auth.RequireUser(httpx.Wrap(h.ledger)))
}

func (h *Handlers) balance(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	bal, err := h.store.Balance(r.Context(), nil, account.ID)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"wallet": bal})
}

func (h *Handlers) ledger(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	entries, total, err := h.store.Ledger(r.Context(), account.ID, limit, offset)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"total":   total,
	})
}
