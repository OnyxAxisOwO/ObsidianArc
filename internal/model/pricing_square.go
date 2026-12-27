package model

import (
	"errors"
	"math"
	"net/http"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
)

// The model square is the public pricing catalogue. Its response is built from
// a dedicated DTO rather than from Model: provider id, provider name, base URL,
// provider kind and credentials are not fields here, so no later edit can leak
// them by forgetting to strip them. The model's public identity is APIRef:
// api_name when the operator configured one, otherwise the upstream model id,
// matching /api/models and /v1/models. An operator who wants the upstream id
// private sets api_name (and display_name).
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

// Publishing the square publishes the names and multipliers of the groups
// listed here. The handler filters the list to groups that can reach at least
// one visible model, so unrelated internal groups stay out of it.

type SquareModel struct {
	// Copyable public id for usable rows (api_name when set, else the
	// upstream model id). Empty on view-only rows so two rows never advertise
	// the same copyable name and a card without use permission offers none.
	APIName     string `json:"api_name,omitempty"`
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
	Avatar      string `json:"avatar"`
	Usable      bool   `json:"usable"`
	Capabilities
	ReasoningTiers []PublicTier `json:"reasoning_tiers,omitempty"`
	// Names of published groups that can reach this model (allow_all_models
	// groups plus groups with an explicit use/view grant), in group listing
	// order. The square filters cards by the selected group chip with these.
	GroupNames []string     `json:"group_names,omitempty"`
	Endpoints  []string     `json:"endpoints"`
	Pricing    PricingQuote `json:"pricing"`
}

// PricingQuote carries rates effective at a group multiplier of 1: the model's
// own multiplier and any tier multiplier are already applied. A reader
// multiplies by the group's billing_multiplier to see what billing charges
// that group. When Tiers is present every bracket is listed with resolved
// rates; the scalar PerMillion fields then hold the first bracket for older
// readers and must not be presented as the whole price.
type PricingQuote struct {
	Mode       PricingMode             `json:"mode"`
	PerMillion *PricingQuotePerMillion `json:"per_million,omitempty"`
	Legacy     *PricingQuoteLegacy     `json:"legacy,omitempty"`
	Tiered     bool                    `json:"tiered,omitempty"`
	TierMode   TierMode                `json:"tier_mode,omitempty"`
	Tiers      []PricingQuoteTier      `json:"tiers,omitempty"`
	// ImageRequestPrice is the per-picture base at group multiplier 1 as image
	// billing settles it: CalculateCost(empty, 1).Credits, already rounded to
	// micros for per_million rates and unrounded for legacy weights. Nil means
	// the model has no effective image endpoint; a non-nil 0 means a free image.
	ImageRequestPrice *float64 `json:"image_request_price,omitempty"`
	// AudioRequestPrice is the per-request base at group multiplier 1 as
	// audio billing settles it: CalculateCost(empty, 1).Credits, already
	// rounded to micros for per_million rates and unrounded for legacy weights.
	// Nil means the model has no effective audio endpoint; a non-nil 0 means
	// free audio.
	AudioRequestPrice *float64 `json:"audio_request_price,omitempty"`
}

// PricingQuoteTier is one resolved context bracket, effective at a group
// multiplier of 1. UpToTokens 0 marks the unbounded top bracket. Multiplier is
// the combined model-and-tier multiplier already reflected in the rates; it is
// informational and must not be applied a second time.
type PricingQuoteTier struct {
	UpToTokens            int     `json:"up_to_tokens"`
	InputPricePerM        float64 `json:"input_price_per_m"`
	OutputPricePerM       float64 `json:"output_price_per_m"`
	ThinkingPricePerM     float64 `json:"thinking_price_per_m"`
	CacheReadPricePerM    float64 `json:"cache_read_price_per_m"`
	CacheWritePricePerM   float64 `json:"cache_write_per_m"`
	CacheWrite1hPricePerM float64 `json:"cache_write_1h_per_m"`
	RequestPrice          float64 `json:"request_price"`
	Multiplier            float64 `json:"multiplier"`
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
	// Runtime routing is one hop: a routed row is dialled through its target's
	// provider, while its capabilities stay the listed row's. Look up the
	// unique target provider kinds once for the whole listing.
	routeTargets := make([]string, 0)
	seenTargets := map[string]bool{}
	for _, record := range records {
		if record.RouteToID != "" && !seenTargets[record.RouteToID] {
			seenTargets[record.RouteToID] = true
			routeTargets = append(routeTargets, record.RouteToID)
		}
	}
	targetKinds, err := h.models.RouteProviderKinds(ctx, routeTargets)
	if err != nil {
		return httpx.Internal(err)
	}
	// Only groups that can reach at least one visible model are published:
	// the square lists their names and multipliers for the price-preview
	// switch, and an unrelated internal group is not part of that catalogue.
	modelIDs := make([]string, 0, len(records))
	visibleModels := make(map[string]bool, len(records))
	for _, record := range records {
		modelIDs = append(modelIDs, record.ID)
		visibleModels[record.ID] = true
	}
	modelGrants, err := h.models.ModelGroupIDs(ctx, modelIDs)
	if err != nil {
		return httpx.Internal(err)
	}
	grantedGroupIDs := map[string]bool{}
	for _, groupIDs := range modelGrants {
		for _, groupID := range groupIDs {
			grantedGroupIDs[groupID] = true
		}
	}
	squareGroups := make([]SquareGroup, 0, len(allGroups))
	for _, record := range allGroups {
		visible := (record.AllowAllModels && len(visibleModels) > 0) || grantedGroupIDs[record.ID]
		if !visible {
			continue
		}
		squareGroups = append(squareGroups, SquareGroup{
			Name:              record.Name,
			BillingMultiplier: effectiveGroupMultiplier(record.BillingMultiplier),
		})
	}
	// A signed-in account's own group is already disclosed in current_group,
	// even when that group reaches no visible model (an administrator in a
	// grant-less group, for example). Include it in the switch list when it
	// is absent so the selected chip and the quoted multiplier agree.
	if signedIn && current != nil && current.Name != "" {
		present := false
		for _, group := range squareGroups {
			if group.Name == current.Name {
				present = true
				break
			}
		}
		if !present {
			squareGroups = append(squareGroups, *current)
		}
	}
	published := make(map[string]bool, len(squareGroups))
	for _, record := range squareGroups {
		published[record.Name] = true
	}
	defaultGroupName := ""
	if published[defaultGroup.Name] {
		defaultGroupName = defaultGroup.Name
	}
	adminGroupName := ""
	if isAdmin && current != nil {
		adminGroupName = current.Name
	}
	groupNames := squareGroupNames(records, allGroups, modelGrants, published, adminGroupName)
	models := make([]SquareModel, 0, len(records))
	for _, record := range records {
		models = append(models, toSquareModel(
			record,
			claims[PublicName(record.APIName, record.ModelID)],
			effectiveProviderKind(record, targetKinds),
			groupNames[record.ID],
		))
	}
	return httpx.WriteJSON(w, http.StatusOK, SquareResponse{
		Models:       models,
		Groups:       squareGroups,
		DefaultGroup: defaultGroupName,
		CurrentGroup: current,
	})
}

func toSquareModel(record Model, claims int, providerKind adapter.Kind, groupNames []string) SquareModel {
	return toSquareModelFor(record, claims, providerKind, groupNames, record.Capabilities)
}

func toSquareModelFor(record Model, claims int, providerKind adapter.Kind, groupNames []string, caps any) SquareModel {
	pricing := quotePricingFor(record, caps)
	if pricing.ImageRequestPrice != nil && !supportsImageEndpoint(record, providerKind) {
		pricing.ImageRequestPrice = nil
	}
	speech, transcription := audioCapabilitiesOf(caps)
	if pricing.AudioRequestPrice != nil && !supportsAudioEndpoint(providerKind, speech, transcription) {
		pricing.AudioRequestPrice = nil
	}
	out := SquareModel{
		DisplayName:  record.DisplayName,
		Description:  record.Description,
		Avatar:       record.Avatar,
		Usable:       record.Usable,
		Capabilities: record.Capabilities,
		Endpoints:    squareEndpointsFor(record, providerKind, caps),
		Pricing:      pricing,
		GroupNames:   groupNames,
	}
	if record.Usable {
		out.APIName = APIRef(record.ID, record.ModelID, record.APIName, claims)
	}
	for _, tier := range record.ReasoningTiers {
		out.ReasoningTiers = append(out.ReasoningTiers, PublicTier{ID: tier.ID, Name: tier.Name})
	}
	return out
}

// squareGroupNames assigns each listed model the names of published groups
// that can reach it: every allow_all_models group plus any group with a
// group_models row (use or view) for that model. Names follow the group
// listing order, and groups outside the published set are omitted so no
// unrelated internal group is disclosed. A signed-in administrator can reach
// every listed row, so the administrator's own group is appended when the
// grants alone did not include it.
func squareGroupNames(records []Model, allGroups []group.Group, grants map[string][]string, published map[string]bool, adminGroup string) map[string][]string {
	granted := make(map[string]map[string]bool, len(grants))
	for modelID, groupIDs := range grants {
		set := make(map[string]bool, len(groupIDs))
		for _, groupID := range groupIDs {
			set[groupID] = true
		}
		granted[modelID] = set
	}
	out := make(map[string][]string, len(records))
	for _, record := range records {
		names := make([]string, 0, len(allGroups))
		seen := make(map[string]bool, len(allGroups)+1)
		for _, candidate := range allGroups {
			if !published[candidate.Name] {
				continue
			}
			if !candidate.AllowAllModels && !granted[record.ID][candidate.ID] {
				continue
			}
			if seen[candidate.Name] {
				continue
			}
			seen[candidate.Name] = true
			names = append(names, candidate.Name)
		}
		if adminGroup != "" && !seen[adminGroup] {
			names = append(names, adminGroup)
		}
		if len(names) > 0 {
			out[record.ID] = names
		}
	}
	return out
}

// effectiveProviderKind is the provider kind runtime Authorize will dial for
// this row. A route is one hop: the call goes through the target's provider,
// while the capabilities stay the listed row's. A routed row whose target is
// missing, disabled or behind a disabled provider has no callable provider,
// so it returns empty rather than falling back to the listed row's own kind;
// an unrouted row keeps its own kind.
func effectiveProviderKind(record Model, targetKinds map[string]adapter.Kind) adapter.Kind {
	if record.RouteToID != "" {
		return targetKinds[record.RouteToID]
	}
	return record.ProviderKind
}

// squareEndpoints lists the /v1 routes the compatibility layer serves for the
// model. The layer translates between OpenAI Chat, Anthropic Messages and
// OpenAI Responses for every provider, so a chat model answers on all three.
// Both image routes are served by the compatibility layer for the OpenAI
// adapter, which handles generations and edits alike. The Anthropic adapter
// refuses image generation, so an image-capable row behind it must not
// advertise endpoints that can only fail. providerKind is the effective kind
// (the route target's when routed), and SupportsImageGen stays the listed
// row's, matching what compat/images.go checks at runtime.
//
// Audio capabilities are probed through the optional audioCapabilitySource
// interface (see AudioCapabilities). Audio-marked rows are hidden from the
// chat picker, so they advertise no chat endpoints; their audio endpoints
// appear only for the effective OpenAI adapter that serves /v1/audio/*, while
// valid image endpoints stay when the row is image-capable too.
func squareEndpoints(m Model, providerKind adapter.Kind) []string {
	return squareEndpointsFor(m, providerKind, m.Capabilities)
}

// audioCapabilitySource is the optional audio capability probe. The square
// consumes audio through this interface rather than naming capability fields,
// so a branch without audio support still compiles and advertises chat rows.
type audioCapabilitySource interface {
	AudioCapabilities() (speech, transcription bool)
}

func audioCapabilitiesOf(caps any) (speech, transcription bool) {
	if source, ok := caps.(audioCapabilitySource); ok {
		return source.AudioCapabilities()
	}
	return false, false
}

func supportsAudioEndpoint(providerKind adapter.Kind, speech, transcription bool) bool {
	return providerKind == adapter.KindOpenAI && (speech || transcription)
}

func squareEndpointsFor(m Model, providerKind adapter.Kind, caps any) []string {
	if m.RouteToID != "" && providerKind == "" {
		return []string{}
	}
	speech, transcription := audioCapabilitiesOf(caps)
	out := make([]string, 0, 5)
	if !speech && !transcription {
		out = append(out, "/v1/chat/completions", "/v1/messages", "/v1/responses")
	}
	if providerKind == adapter.KindOpenAI {
		if speech {
			out = append(out, "/v1/audio/speech")
		}
		if transcription {
			out = append(out, "/v1/audio/transcriptions")
		}
	}
	if supportsImageEndpoint(m, providerKind) {
		out = append(out, "/v1/images/generations", "/v1/images/edits")
	}
	return out
}

func supportsImageEndpoint(m Model, providerKind adapter.Kind) bool {
	return m.SupportsImageGen && providerKind == adapter.KindOpenAI
}

func quotePricing(m Model) PricingQuote {
	return quotePricingFor(m, m.Capabilities)
}

func quotePricingFor(m Model, caps any) PricingQuote {
	modelMult := m.effectiveMultiplier(1)
	var imageRequestPrice *float64
	if m.SupportsImageGen {
		// Image calls settle CalculateCost(empty, 1).Credits times the group
		// multiplier. Keep it separate from request_price, which stays the raw
		// chat rate for ordinary and hybrid models alike.
		base := m.CalculateCost(adapter.Usage{}, 1).Credits
		imageRequestPrice = &base
	}
	var audioRequestPrice *float64
	if speech, transcription := audioCapabilitiesOf(caps); speech || transcription {
		// Audio calls settle CalculateCost(empty, 1).Credits times the group
		// multiplier, like an image; keep it separate from the raw chat
		// request price.
		base := m.CalculateCost(adapter.Usage{}, 1).Credits
		audioRequestPrice = &base
	}
	if m.PricingMode != PricingPerMillion {
		return PricingQuote{
			Mode:              PricingLegacy,
			ImageRequestPrice: imageRequestPrice,
			AudioRequestPrice: audioRequestPrice,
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
	quote := PricingQuote{Mode: PricingPerMillion, ImageRequestPrice: imageRequestPrice, AudioRequestPrice: audioRequestPrice}
	if len(tiers) > 0 {
		quote.Tiered = true
		quote.TierMode = m.PricingTierMode
		if !quote.TierMode.Valid() {
			quote.TierMode = TierModeFlat
		}
		for _, tier := range tiers {
			resolved := rates.applyTier(tier)
			bracketMult := modelMult * resolved.tierMult
			quote.Tiers = append(quote.Tiers, PricingQuoteTier{
				UpToTokens:            tier.UpToTokens,
				InputPricePerM:        resolved.input * bracketMult,
				OutputPricePerM:       resolved.output * bracketMult,
				ThinkingPricePerM:     resolved.thinking * bracketMult,
				CacheReadPricePerM:    resolved.cacheRead * bracketMult,
				CacheWritePricePerM:   resolved.cacheWrite5m * bracketMult,
				CacheWrite1hPricePerM: resolved.cacheWrite1h * bracketMult,
				RequestPrice:          max(0.0, m.RequestPrice) * bracketMult,
				Multiplier:            bracketMult,
			})
		}
		// The scalar fields keep the first bracket for older readers.
		first := quote.Tiers[0]
		quote.PerMillion = &PricingQuotePerMillion{
			InputPerM:        first.InputPricePerM,
			OutputPerM:       first.OutputPricePerM,
			ThinkingPerM:     first.ThinkingPricePerM,
			CacheReadPerM:    first.CacheReadPricePerM,
			CacheWritePerM:   first.CacheWritePricePerM,
			CacheWrite1hPerM: first.CacheWrite1hPricePerM,
			RequestPrice:     first.RequestPrice,
		}
		return quote
	}
	quote.PerMillion = &PricingQuotePerMillion{
		InputPerM:        rates.input * modelMult,
		OutputPerM:       rates.output * modelMult,
		ThinkingPerM:     rates.thinking * modelMult,
		CacheReadPerM:    rates.cacheRead * modelMult,
		CacheWritePerM:   rates.cacheWrite5m * modelMult,
		CacheWrite1hPerM: rates.cacheWrite1h * modelMult,
		RequestPrice:     max(0.0, m.RequestPrice) * modelMult,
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
