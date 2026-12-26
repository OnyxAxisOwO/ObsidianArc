package admin

import (
	"context"
	"errors"
	"net/http"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/provider"
)

// Providers and models: the administrative half of the catalogue.

const maxProviderBody = 32 * 1024

// A provider's own body carries its keys as well, as many as it may hold.
const maxProviderKeysBody = maxProviderBody + provider.MaxAPIKeys*provider.MaxAPIKeyChars

type providerRequest struct {
	Name             string                  `json:"name"`
	Kind             adapter.Kind            `json:"kind"`
	BaseURL          string                  `json:"base_url"`
	AllowInsecure    *bool                   `json:"allow_insecure"`
	APIKey           *string                 `json:"api_key"`
	Headers          *map[string]string      `json:"headers"`
	AnthropicVersion *string                 `json:"anthropic_version"`
	ReasoningStyle   *adapter.ReasoningStyle `json:"reasoning_style"`
	TimeoutSeconds   *int                    `json:"timeout_seconds"`
	Enabled          *bool                   `json:"enabled"`
	SortOrder        *int                    `json:"sort_order"`
	// Keys typed beside the ones kept, for a provider that takes several.
	APIKeys []string `json:"api_keys"`
	// The positions of the stored keys to keep (on a duplicate, of the
	// source's), and the hints those positions were read from.
	KeepKeys    *[]int                `json:"keep_keys"`
	KeyHints    []string              `json:"key_hints"`
	KeyRevision int64                 `json:"key_revision"`
	KeyRotation *provider.KeyRotation `json:"key_rotation"`
	// A provider to take the API key from, set when this request is a
	// duplicate of an existing one. The key itself is never sent here — the
	// browser has never had it.
	CopyKeyFrom *string `json:"copy_key_from"`
}

func (h *Handlers) listProviders(w http.ResponseWriter, r *http.Request) error {
	records, err := h.providers.List(r.Context())
	if err != nil {
		return httpx.Internal(err)
	}
	// provider.Provider has no API key field at all, so this cannot leak one.
	// Header values leave as hints only, as in every other provider response.
	for i := range records {
		records[i] = records[i].Masked()
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"providers": records})
}

func (h *Handlers) createProvider(w http.ResponseWriter, r *http.Request) error {
	var body providerRequest
	if err := httpx.DecodeJSON(w, r, &body, maxProviderKeysBody); err != nil {
		return err
	}
	if body.CopyKeyFrom != nil && !id.Valid(*body.CopyKeyFrom) {
		return httpx.BadRequestCode("malformed_provider_id", "Malformed provider id.")
	}

	in := provider.CreateInput{
		Name:    body.Name,
		Kind:    body.Kind,
		BaseURL: body.BaseURL,
		Enabled: true,
	}
	if body.APIKey != nil {
		in.APIKey = *body.APIKey
	}
	if body.CopyKeyFrom != nil {
		in.CopyKeyFrom = *body.CopyKeyFrom
	}
	in.APIKeys, in.KeepKeys, in.KeyRevision = body.APIKeys, body.KeepKeys, body.KeyRevision
	if body.KeyRotation != nil {
		in.KeyRotation = *body.KeyRotation
	}
	if body.AllowInsecure != nil {
		in.AllowInsecure = *body.AllowInsecure
	}
	if body.Headers != nil {
		in.Headers = *body.Headers
	}
	if body.AnthropicVersion != nil {
		in.AnthropicVersion = *body.AnthropicVersion
	}
	if body.ReasoningStyle != nil {
		in.ReasoningStyle = *body.ReasoningStyle
	}
	if body.TimeoutSeconds != nil {
		in.TimeoutSeconds = *body.TimeoutSeconds
	}
	if body.Enabled != nil {
		in.Enabled = *body.Enabled
	}
	if body.SortOrder != nil {
		in.SortOrder = *body.SortOrder
	}

	// The store decides whether this caller may choose the address, as it does
	// for an edit, so there is one rule rather than a check here that could
	// drift from it.
	record, err := h.providers.Create(r.Context(), in, auth.MustUser(r.Context()).IsSuperAdmin())
	if err != nil {
		return translateProviderError(err)
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"provider": record.Masked()})
}

func (h *Handlers) updateProvider(w http.ResponseWriter, r *http.Request) error {
	providerID, err := pathID(r, "id")
	if err != nil {
		return err
	}

	var body providerRequest
	if err := httpx.DecodeJSON(w, r, &body, maxProviderKeysBody); err != nil {
		return err
	}

	update := provider.Update{
		AllowInsecure:    body.AllowInsecure,
		APIKey:           body.APIKey,
		AddKeys:          body.APIKeys,
		KeepKeys:         body.KeepKeys,
		KeyRevision:      body.KeyRevision,
		KeyRotation:      body.KeyRotation,
		Headers:          body.Headers,
		AnthropicVersion: body.AnthropicVersion,
		ReasoningStyle:   body.ReasoningStyle,
		TimeoutSeconds:   body.TimeoutSeconds,
		Enabled:          body.Enabled,
		SortOrder:        body.SortOrder,
	}
	// Name, kind and base URL arrive as plain fields rather than pointers
	// because the form always submits all three; an empty one means "unset",
	// which validation rejects.
	if body.Name != "" {
		update.Name = &body.Name
	}
	if body.Kind != "" {
		update.Kind = &body.Kind
	}
	if body.BaseURL != "" {
		update.BaseURL = &body.BaseURL
	}

	// Whether the address may move is decided in the store, against the row it
	// holds under its lock: a check made here on a copy could already be stale.
	record, err := h.providers.Update(r.Context(), providerID, update, auth.MustUser(r.Context()).IsSuperAdmin())
	if err != nil {
		return translateProviderError(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"provider": record.Masked()})
}

func (h *Handlers) deleteProvider(w http.ResponseWriter, r *http.Request) error {
	providerID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := h.providers.Delete(r.Context(), providerID); err != nil {
		return translateProviderError(err)
	}
	return httpx.NoContent(w)
}

// detectModels asks the provider what it actually serves.
//
// This runs on the server, not in the browser, which is the whole difference
// from the standalone build: the credential never leaves the process, and an
// endpoint that refuses cross-origin requests works anyway.
func (h *Handlers) detectModels(w http.ResponseWriter, r *http.Request) error {
	providerID, err := pathID(r, "id")
	if err != nil {
		return err
	}

	// Listing sends the stored key upstream, and the operator has switched
	// this provider off. Authorize refuses a disabled provider for the same
	// reason, so the listing does too.
	owner, err := h.providers.ByID(r.Context(), providerID)
	if err != nil {
		return translateProviderError(err)
	}
	if !owner.Enabled {
		return httpx.Conflict("provider_disabled", "This provider is switched off. Switch it on before listing its models.")
	}

	resolved, err := h.providers.Resolve(r.Context(), providerID)
	if err != nil {
		return translateProviderError(err)
	}

	remote, err := h.registry.ListModels(r.Context(), resolved)
	if err != nil {
		return translateAdapterError(err)
	}

	// Marking what is already configured lets the UI disable those rows
	// instead of letting an administrator create a duplicate and be told off
	// by a constraint.
	existing, err := h.models.ListAll(r.Context(), providerID)
	if err != nil {
		return httpx.Internal(err)
	}
	known := make(map[string]bool, len(existing))
	for _, record := range existing {
		known[record.ModelID] = true
	}

	type detected struct {
		ModelID     string `json:"model_id"`
		DisplayName string `json:"display_name"`
		Configured  bool   `json:"configured"`
	}
	out := make([]detected, 0, len(remote))
	for _, entry := range remote {
		out = append(out, detected{
			ModelID:     entry.ID,
			DisplayName: entry.DisplayName,
			Configured:  known[entry.ID],
		})
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": out})
}

// --- models --------------------------------------------------------------------

type modelRequest struct {
	ProviderID   string  `json:"provider_id"`
	ModelID      *string `json:"model_id"`
	APIName      *string `json:"api_name"`
	SystemPrompt *string `json:"system_prompt"`
	DisplayName  *string `json:"display_name"`
	Description  *string `json:"description"`
	Avatar       *string `json:"avatar"`
	Enabled      *bool   `json:"enabled"`
	Hidden       *bool   `json:"hidden"`
	SortOrder    *int    `json:"sort_order"`

	// Empty clears the route. Administrative only: the model listing
	// users see carries neither of these fields.
	RouteToID       *string                 `json:"route_to_id"`
	ReasoningStyle  *adapter.ReasoningStyle `json:"reasoning_style"`
	ReasoningTiers  *[]model.ReasoningTier  `json:"reasoning_tiers"`
	RequestOverride *string                 `json:"request_override"`

	// Group access grants configured from the model editor.
	GroupGrants *[]model.ModelGroupGrant `json:"group_grants"`

	SupportsReasoning    *bool `json:"supports_reasoning"`
	SupportsImages       *bool `json:"supports_images"`
	SupportsVision       *bool `json:"supports_vision"`
	SupportsStreaming    *bool `json:"supports_streaming"`
	SupportsSystemPrompt *bool `json:"supports_system_prompt"`
	SupportsTools        *bool `json:"supports_tools"`
	SupportsImageGen     *bool `json:"supports_image_gen"`
	SupportsChatImageGen *bool `json:"supports_chat_image_gen"`
	SupportsTTS          *bool `json:"supports_tts"`
	SupportsASR          *bool `json:"supports_asr"`
	EmulateTools         *bool `json:"emulate_tools"`
	ContextWindow        *int  `json:"context_window"`
	MaxOutputTokens      *int  `json:"max_output_tokens"`

	RequestWeight        *float64 `json:"request_weight"`
	InputTokenWeight     *float64 `json:"input_token_weight"`
	OutputTokenWeight    *float64 `json:"output_token_weight"`
	ReasoningTokenWeight *float64 `json:"reasoning_token_weight"`

	PricingMode           *model.PricingMode   `json:"pricing_mode"`
	InputPricePerM        *float64             `json:"input_price_per_m"`
	OutputPricePerM       *float64             `json:"output_price_per_m"`
	ThinkingPricePerM     *float64             `json:"thinking_price_per_m"`
	CacheReadPricePerM    *float64             `json:"cache_read_price_per_m"`
	CacheWritePricePerM   *float64             `json:"cache_write_price_per_m"`
	CacheWrite1hPricePerM *float64             `json:"cache_write_1h_price_per_m"`
	RequestPrice          *float64             `json:"request_price"`
	PriceMultiplier       *float64             `json:"price_multiplier"`
	PricingTierMode       *model.TierMode      `json:"pricing_tier_mode"`
	PricingTiers          *[]model.PricingTier `json:"pricing_tiers"`
	EnablePromptCache     *bool                `json:"enable_prompt_cache"`
}

// update is the edit a request asks for, field for field: nil keeps what the
// model has. createInput writes the same fields through it, so the two paths
// share one list, and TestEveryModelFieldReachesTheStore holds that list to the
// request's own.
func (body modelRequest) update() model.Update {
	return model.Update{
		ModelID:               body.ModelID,
		APIName:               body.APIName,
		SystemPrompt:          body.SystemPrompt,
		DisplayName:           body.DisplayName,
		Description:           body.Description,
		Avatar:                body.Avatar,
		Enabled:               body.Enabled,
		Hidden:                body.Hidden,
		SortOrder:             body.SortOrder,
		SupportsReasoning:     body.SupportsReasoning,
		SupportsImages:        body.SupportsImages,
		SupportsVision:        body.SupportsVision,
		SupportsStreaming:     body.SupportsStreaming,
		SupportsSystemPrompt:  body.SupportsSystemPrompt,
		SupportsTools:         body.SupportsTools,
		SupportsImageGen:      body.SupportsImageGen,
		SupportsChatImageGen:  body.SupportsChatImageGen,
		SupportsTTS:           body.SupportsTTS,
		SupportsASR:           body.SupportsASR,
		EmulateTools:          body.EmulateTools,
		ContextWindow:         body.ContextWindow,
		MaxOutputTokens:       body.MaxOutputTokens,
		RequestWeight:         body.RequestWeight,
		InputTokenWeight:      body.InputTokenWeight,
		OutputTokenWeight:     body.OutputTokenWeight,
		ReasoningTokenWeight:  body.ReasoningTokenWeight,
		PricingMode:           body.PricingMode,
		InputPricePerM:        body.InputPricePerM,
		OutputPricePerM:       body.OutputPricePerM,
		ThinkingPricePerM:     body.ThinkingPricePerM,
		CacheReadPricePerM:    body.CacheReadPricePerM,
		CacheWritePricePerM:   body.CacheWritePricePerM,
		CacheWrite1hPricePerM: body.CacheWrite1hPricePerM,
		RequestPrice:          body.RequestPrice,
		PriceMultiplier:       body.PriceMultiplier,
		PricingTierMode:       body.PricingTierMode,
		PricingTiers:          body.PricingTiers,
		EnablePromptCache:     body.EnablePromptCache,
		RouteToID:             body.RouteToID,
		ReasoningStyle:        body.ReasoningStyle,
		ReasoningTiers:        body.ReasoningTiers,
		RequestOverride:       body.RequestOverride,
		GroupGrants:           body.GroupGrants,
	}
}

// createInput is a new model: the defaults one created here takes, with what
// the request sent written over them.
func (body modelRequest) createInput() model.CreateInput {
	in := model.CreateInput{
		ProviderID: body.ProviderID,
		Enabled:    true,
		Capabilities: model.Capabilities{
			SupportsStreaming:    true,
			SupportsSystemPrompt: true,
		},
		// Neutral by default: one credit per thousand tokens either way, and
		// nothing charged simply for asking.
		Weights: model.Weights{InputToken: 1, OutputToken: 1, ReasoningToken: 1},
		Pricing: model.DefaultPricing(),
	}
	u := body.update()
	setIf(&in.ModelID, u.ModelID)
	setIf(&in.APIName, u.APIName)
	setIf(&in.SystemPrompt, u.SystemPrompt)
	setIf(&in.DisplayName, u.DisplayName)
	setIf(&in.Description, u.Description)
	setIf(&in.Avatar, u.Avatar)
	setIf(&in.Enabled, u.Enabled)
	setIf(&in.Hidden, u.Hidden)
	setIf(&in.SortOrder, u.SortOrder)
	setIf(&in.RouteToID, u.RouteToID)
	setIf(&in.ReasoningStyle, u.ReasoningStyle)
	setIf(&in.ReasoningTiers, u.ReasoningTiers)
	setIf(&in.RequestOverride, u.RequestOverride)
	// Written with the model, so a refused grant leaves no model behind.
	in.GroupGrants = u.GroupGrants

	setIf(&in.SupportsReasoning, u.SupportsReasoning)
	setIf(&in.SupportsImages, u.SupportsImages)
	setIf(&in.SupportsVision, u.SupportsVision)
	setIf(&in.SupportsStreaming, u.SupportsStreaming)
	setIf(&in.SupportsSystemPrompt, u.SupportsSystemPrompt)
	setIf(&in.SupportsTools, u.SupportsTools)
	setIf(&in.SupportsImageGen, u.SupportsImageGen)
	setIf(&in.SupportsChatImageGen, u.SupportsChatImageGen)
	setIf(&in.SupportsTTS, u.SupportsTTS)
	setIf(&in.SupportsASR, u.SupportsASR)
	setIf(&in.EmulateTools, u.EmulateTools)
	setIf(&in.ContextWindow, u.ContextWindow)
	setIf(&in.MaxOutputTokens, u.MaxOutputTokens)

	setIf(&in.Weights.Request, u.RequestWeight)
	setIf(&in.Weights.InputToken, u.InputTokenWeight)
	setIf(&in.Weights.OutputToken, u.OutputTokenWeight)
	setIf(&in.Weights.ReasoningToken, u.ReasoningTokenWeight)

	setIf(&in.Pricing.PricingMode, u.PricingMode)
	setIf(&in.Pricing.InputPricePerM, u.InputPricePerM)
	setIf(&in.Pricing.OutputPricePerM, u.OutputPricePerM)
	setIf(&in.Pricing.ThinkingPricePerM, u.ThinkingPricePerM)
	setIf(&in.Pricing.CacheReadPricePerM, u.CacheReadPricePerM)
	setIf(&in.Pricing.CacheWritePricePerM, u.CacheWritePricePerM)
	setIf(&in.Pricing.CacheWrite1hPricePerM, u.CacheWrite1hPricePerM)
	setIf(&in.Pricing.RequestPrice, u.RequestPrice)
	setIf(&in.Pricing.PriceMultiplier, u.PriceMultiplier)
	setIf(&in.Pricing.PricingTierMode, u.PricingTierMode)
	setIf(&in.Pricing.PricingTiers, u.PricingTiers)
	setIf(&in.EnablePromptCache, u.EnablePromptCache)
	return in
}

func (h *Handlers) listModels(w http.ResponseWriter, r *http.Request) error {
	providerID := r.URL.Query().Get("provider_id")
	if providerID != "" && !id.Valid(providerID) {
		return httpx.BadRequestCode("malformed_provider_id", "Malformed provider id.")
	}

	records, err := h.models.ListAll(r.Context(), providerID)
	if err != nil {
		return httpx.Internal(err)
	}

	allGrants, err := h.models.AllModelGrants(r.Context())
	if err != nil {
		return httpx.Internal(err)
	}
	for i := range records {
		records[i].GroupGrants = allGrants[records[i].ID]
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"models": records})
}

func (h *Handlers) createModel(w http.ResponseWriter, r *http.Request) error {
	var body modelRequest
	if err := httpx.DecodeJSON(w, r, &body, maxProviderBody); err != nil {
		return err
	}
	if !id.Valid(body.ProviderID) {
		return httpx.BadRequestCode("provider_required", "A provider is required.")
	}
	if _, err := h.providers.ByID(r.Context(), body.ProviderID); err != nil {
		return translateProviderError(err)
	}
	if err := h.checkRoute(r.Context(), "", body); err != nil {
		return err
	}
	if err := checkModelGroupAccess(body.GroupGrants); err != nil {
		return err
	}

	record, err := h.models.Create(r.Context(), body.createInput())
	if err != nil {
		return model.TranslateError(err)
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"model": record})
}

func (h *Handlers) updateModel(w http.ResponseWriter, r *http.Request) error {
	modelID, err := pathID(r, "id")
	if err != nil {
		return err
	}

	var body modelRequest
	if err := httpx.DecodeJSON(w, r, &body, maxProviderBody); err != nil {
		return err
	}
	if err := h.checkRoute(r.Context(), modelID, body); err != nil {
		return err
	}
	if err := checkModelGroupAccess(body.GroupGrants); err != nil {
		return err
	}

	record, err := h.models.Update(r.Context(), modelID, body.update())
	if err != nil {
		return model.TranslateError(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"model": record})
}

// checkModelGroupAccess answers a bad access word with its 400 before any write
// begins. The grants share the model's transaction, so a refusal there would
// roll the whole save back, and this check is what keeps it a 400 rather than
// the 500 the write would give.
func checkModelGroupAccess(grants *[]model.ModelGroupGrant) error {
	if grants == nil {
		return nil
	}
	for _, grant := range *grants {
		if err := model.CheckAccess(grant.Access); err != nil {
			return model.TranslateError(err)
		}
	}
	return nil
}

// checkRoute answers the routes that cannot work before anything is written,
// with a sentence for the editor. It reads outside any lock, so it is not the
// guard: model.Store repeats these checks, and the incoming ones this cannot
// see, under the rows' own locks, which is what holds against a concurrent
// write. Resolution is a single hop by design, so a chain would silently do
// something other than what the second link says.
func (h *Handlers) checkRoute(ctx context.Context, modelID string, body modelRequest) error {
	if body.RouteToID == nil || *body.RouteToID == "" {
		return nil
	}
	targetID := *body.RouteToID
	if !id.Valid(targetID) {
		return httpx.BadRequestCode("malformed_model_id", "Malformed model id.")
	}
	if targetID == modelID {
		return httpx.BadRequestCode("route_to_self", "A model cannot route to itself.")
	}
	target, err := h.models.ByID(ctx, targetID)
	// The pre-check reads the target before the store does, so it has to say
	// the same thing the store would: a missing target is not an unavailable
	// model being saved.
	if errors.Is(err, model.ErrNotFound) {
		return model.TranslateError(model.ErrRouteTargetMissing)
	}
	if err != nil {
		return model.TranslateError(err)
	}
	if target.RouteToID != "" {
		return httpx.BadRequestCode("route_chained", "That model is itself routed elsewhere; routes are a single hop.")
	}
	return nil
}

// reorderModels takes the listing in the order it should be read.
//
// Every id is checked before anything is written: a list with one typo in it
// would otherwise reorder most of the catalogue and silently drop the row
// that was actually being moved.
func (h *Handlers) reorderModels(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := httpx.DecodeJSON(w, r, &body, maxProviderBody); err != nil {
		return err
	}
	seen := make(map[string]bool, len(body.IDs))
	for _, modelID := range body.IDs {
		if !id.Valid(modelID) {
			return httpx.BadRequestCode("malformed_model_id", "Malformed model id.")
		}
		if seen[modelID] {
			return httpx.BadRequestCode("order_duplicate_model", "The same model appears twice in the order.")
		}
		seen[modelID] = true
	}

	if err := h.models.Reorder(r.Context(), body.IDs); err != nil {
		return model.TranslateError(err)
	}
	return httpx.NoContent(w)
}

func (h *Handlers) deleteModel(w http.ResponseWriter, r *http.Request) error {
	modelID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := h.models.Delete(r.Context(), modelID); err != nil {
		return model.TranslateError(err)
	}
	return httpx.NoContent(w)
}

func setIf[T any](target *T, value *T) {
	if value != nil {
		*target = *value
	}
}

// translateAdapterError turns an upstream failure into a response. The
// classification the adapter already made is what decides the status, so no
// handler parses a provider's error text.
func translateAdapterError(err error) error {
	var upstream *adapter.Error
	if !errors.As(err, &upstream) {
		return httpx.Internal(err)
	}

	switch upstream.Kind {
	case adapter.ErrorAuth:
		return httpx.BadRequest("%s", upstream.PublicMessage())
	case adapter.ErrorRateLimit:
		return httpx.TooManyRequests("provider_rate_limited", upstream.PublicMessage())
	case adapter.ErrorNetwork:
		return httpx.Unavailable(upstream.PublicMessage()).WithCause(err)
	case adapter.ErrorUpstream:
		return httpx.Unavailable(upstream.PublicMessage()).WithCause(err)
	case adapter.ErrorCancelled:
		return httpx.UnavailableCode("request_cancelled", "The request was cancelled.")
	default:
		return httpx.BadRequest("%s", upstream.PublicMessage())
	}
}
