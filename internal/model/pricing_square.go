package model

import (
	"errors"
	"math"
	"net/http"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
)

// The model square is the public pricing catalogue. Its response is built from
// a dedicated DTO rather than from Model: a provider id, base URL or upstream
// model id that is not a field here cannot be leaked by a later edit that
// forgets to strip it.
type SquareResponse struct {
	Models       []SquareModel `json:"models"`
	Groups       []SquareGroup `json:"groups"`
	DefaultGroup string        `json:"default_group"`
	CurrentGroup *SquareGroup  `json:"current_group,omitempty"`
}

// SquareGroup is all a reader is told about a group: its name and the
// multiplier it applies to the quoted prices. Descriptions are operator notes
// and stay in the backoffice.
type SquareGroup struct {
	Name              string  `json:"name"`
	BillingMultiplier float64 `json:"billing_multiplier"`
}

type SquareModel struct {
	APIName     string `json:"api_name"`
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
	Avatar      string `json:"avatar"`
	Usable      bool   `json:"usable"`
	Capabilities
	ReasoningTiers []PublicTier `json:"reasoning_tiers,omitempty"`
	Endpoints      []string     `json:"endpoints"`
	Pricing        PricingQuote `json:"pricing"`
}

// PricingQuote carries rates effective at a group multiplier of 1: the model's
// own multiplier and, where context tiers are configured, the first bracket
// are already applied. A reader multiplies by the group's billing_multiplier
// to see what billing charges that group.
type PricingQuote struct {
	Mode       PricingMode             `json:"mode"`
	PerMillion *PricingQuotePerMillion `json:"per_million,omitempty"`
	Legacy     *PricingQuoteLegacy     `json:"legacy,omitempty"`
	Tiered     bool                    `json:"tiered,omitempty"`
	TierMode   TierMode                `json:"tier_mode,omitempty"`
}

type PricingQuotePerMillion struct {
	InputPerM        float64 `json:"input_per_m"`
	OutputPerM       float64 `json:"output_per_m"`
	ThinkingPerM     float64 `json:"thinking_per_m"`
	CacheReadPerM    float64 `json:"cache_read_per_m"`
	CacheWritePerM   float64 `json:"cache_write_per_m"`
	CacheWrite1hPerM float64 `json:"cache_write_1h_per_m"`
	RequestPrice     float64 `json:"request_price"`
}

// PricingQuoteLegacy keeps the legacy per-thousand-token weights, which is
// what legacy billing actually charges. Converting them to a per-million
// figure is the reader's choice, not something this response should pretend
// was the stored configuration.
type PricingQuoteLegacy struct {
	Request        float64 `json:"request"`
	InputPer1k     float64 `json:"input_per_1k"`
	OutputPer1k    float64 `json:"output_per_1k"`
	ReasoningPer1k float64 `json:"reasoning_per_1k"`
}

// square serves GET /api/pricing. Anonymous visitors may read it only while
// the square is enabled and public; a signed-in account may read it whenever
// it is enabled, and sees its own group's models and multiplier.
func (h *Handlers) square(w http.ResponseWriter, r *http.Request) error {
	if h.Settings == nil || !h.Settings.Bool(settings.PricingEnabled) {
		return httpx.NotFoundCode("pricing_disabled", "The model square is not available.")
	}
	account, signedIn := auth.UserFrom(r.Context())
	if !signedIn && !h.Settings.Bool(settings.PricingPublic) {
		return httpx.ForbiddenCode("pricing_login_required", "Sign in to view pricing.")
	}
	if h.Groups == nil {
		return httpx.Internal(errors.New("model: pricing needs the group store"))
	}

	ctx := r.Context()
	allGroups, err := h.Groups.List(ctx, nil)
	if err != nil {
		return httpx.Internal(err)
	}
	defaultGroup, err := h.Groups.Default(ctx, nil)
	if err != nil {
		return httpx.Internal(err)
	}

	groupID := defaultGroup.ID
	isAdmin := false
	var current *SquareGroup
	if signedIn {
		groupID = account.GroupID
		isAdmin = account.IsAdmin()
		record, err := h.Groups.ByID(ctx, nil, account.GroupID)
		switch {
		case err == nil:
			current = &SquareGroup{Name: record.Name, BillingMultiplier: effectiveGroupMultiplier(record.BillingMultiplier)}
		case errors.Is(err, group.ErrNotFound):
			// BillingFor charges an account whose group vanished at 1x, so the
			// displayed multiplier has to say the same thing.
			current = &SquareGroup{BillingMultiplier: 1}
		default:
			return httpx.Internal(err)
		}
	}

	records, err := h.models.ListForUser(ctx, groupID, isAdmin)
	if err != nil {
		return httpx.Internal(err)
	}

	// Same claim rule as the picker listing: view-only rows never claim a
	// name in /v1/models, so they do not qualify a usable model's name here
	// either.
	claims := make(map[string]int, len(records))
	for _, record := range records {
		if record.Usable {
			claims[PublicName(record.APIName, record.ModelID)]++
		}
	}
	models := make([]SquareModel, 0, len(records))
	for _, record := range records {
		models = append(models, toSquareModel(record, claims[PublicName(record.APIName, record.ModelID)]))
	}

	squareGroups := make([]SquareGroup, 0, len(allGroups))
	for _, record := range allGroups {
		squareGroups = append(squareGroups, SquareGroup{
			Name:              record.Name,
			BillingMultiplier: effectiveGroupMultiplier(record.BillingMultiplier),
		})
	}
	return httpx.WriteJSON(w, http.StatusOK, SquareResponse{
		Models:       models,
		Groups:       squareGroups,
		DefaultGroup: defaultGroup.Name,
		CurrentGroup: current,
	})
}

func toSquareModel(record Model, claims int) SquareModel {
	out := SquareModel{
		APIName:      APIRef(record.ID, record.ModelID, record.APIName, claims),
		DisplayName:  record.DisplayName,
		Description:  record.Description,
		Avatar:       record.Avatar,
		Usable:       record.Usable,
		Capabilities: record.Capabilities,
		Endpoints:    squareEndpoints(record),
		Pricing:      quotePricing(record),
	}
	for _, tier := range record.ReasoningTiers {
		out.ReasoningTiers = append(out.ReasoningTiers, PublicTier{ID: tier.ID, Name: tier.Name})
	}
	return out
}

// squareEndpoints lists the /v1 routes the compatibility layer serves for the
// model. The layer translates between OpenAI Chat, Anthropic Messages and
// OpenAI Responses for every provider, so a chat model answers on all three;
// an image model also exposes the two image routes.
func squareEndpoints(m Model) []string {
	out := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}
	if m.SupportsImageGen {
		out = append(out, "/v1/images/generations", "/v1/images/edits")
	}
	return out
}

func quotePricing(m Model) PricingQuote {
	modelMult := m.effectiveMultiplier(1)
	if m.PricingMode != PricingPerMillion {
		return PricingQuote{
			Mode: PricingLegacy,
			Legacy: &PricingQuoteLegacy{
				Request:        m.Request * modelMult,
				InputPer1k:     m.InputToken * modelMult,
				OutputPer1k:    m.OutputToken * modelMult,
				ReasoningPer1k: m.ReasoningToken * modelMult,
			},
		}
	}

	rates := m.Pricing.baseRates()
	tiers := sortPricingTiers(m.Pricing.PricingTiers)
	quote := PricingQuote{Mode: PricingPerMillion}
	tierMult := 1.0
	if len(tiers) > 0 {
		rates = rates.applyTier(tiers[0])
		tierMult = rates.tierMult
		quote.Tiered = true
		quote.TierMode = m.PricingTierMode
		if !quote.TierMode.Valid() {
			quote.TierMode = TierModeFlat
		}
	}
	mult := modelMult * tierMult
	quote.PerMillion = &PricingQuotePerMillion{
		InputPerM:        rates.input * mult,
		OutputPerM:       rates.output * mult,
		ThinkingPerM:     rates.thinking * mult,
		CacheReadPerM:    rates.cacheRead * mult,
		CacheWritePerM:   rates.cacheWrite5m * mult,
		CacheWrite1hPerM: rates.cacheWrite1h * mult,
		RequestPrice:     max(0.0, m.RequestPrice) * mult,
	}
	return quote
}

// effectiveGroupMultiplier mirrors quota.Service.BillingFor: a group with no
// usable multiplier charges at 1x, and the square must not advertise a figure
// that disagrees with the settled cost.
func effectiveGroupMultiplier(mult float64) float64 {
	if mult <= 0 || math.IsNaN(mult) || math.IsInf(mult, 0) {
		return 1
	}
	return mult
}
