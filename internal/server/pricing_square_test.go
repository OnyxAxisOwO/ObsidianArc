package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
)

// The model square is a public feature, so its two switches are admin
// settings and the public site description tells the client which of them are
// on before anyone fetches the pricing endpoint.
func TestPricingSettingsAreWritableAndPublishedInSite(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")

	site := func() map[string]any {
		res := in.do(http.MethodGet, "/api/site", nil, nil)
		if res.Code != http.StatusOK {
			t.Fatalf("GET /api/site: %d %s", res.Code, res.Body.String())
		}
		return decode[map[string]any](t, res)
	}

	// Defaults: the square is live and anonymous-readable once upgraded.
	got := site()
	if got["pricing_enabled"] != true || got["pricing_public"] != true {
		t.Fatalf("default site pricing flags = %v / %v, want true / true", got["pricing_enabled"], got["pricing_public"])
	}

	updated := in.do(http.MethodPut, "/api/admin/settings",
		map[string]string{settings.PricingEnabled: "false", settings.PricingPublic: "false"}, admin)
	if updated.Code != http.StatusOK {
		t.Fatalf("save pricing settings: %d %s", updated.Code, updated.Body.String())
	}
	got = site()
	if got["pricing_enabled"] != false || got["pricing_public"] != false {
		t.Fatalf("saved site pricing flags = %v / %v, want false / false", got["pricing_enabled"], got["pricing_public"])
	}

	// Both switches are booleans, or an operator's typo would silently read as
	// off and take the square away.
	bad := in.do(http.MethodPut, "/api/admin/settings",
		map[string]string{settings.PricingEnabled: "maybe"}, admin)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("save invalid pricing.enabled: %d %s, want 400", bad.Code, bad.Body.String())
	}
}
func pricingProvider(t *testing.T, in *instance, admin *session, name, baseURL, apiKey string) string {
	t.Helper()
	return pricingProviderKind(t, in, admin, name, "openai", baseURL, apiKey)
}

func pricingProviderKind(t *testing.T, in *instance, admin *session, name, kind, baseURL, apiKey string) string {
	t.Helper()
	res := in.do(http.MethodPost, "/api/admin/providers", map[string]any{
		"name": name, "kind": kind, "base_url": baseURL, "api_key": apiKey,
	}, admin)
	if res.Code != http.StatusCreated {
		t.Fatalf("create provider %s: %d %s", name, res.Code, res.Body.String())
	}
	return decode[struct{ Provider struct{ ID string } }](t, res).Provider.ID
}

func pricingModel(t *testing.T, in *instance, admin *session, body map[string]any) string {
	t.Helper()
	res := in.do(http.MethodPost, "/api/admin/models", body, admin)
	if res.Code != http.StatusCreated {
		t.Fatalf("create model %v: %d %s", body["model_id"], res.Code, res.Body.String())
	}
	return decode[struct{ Model struct{ ID string } }](t, res).Model.ID
}

func squareModelNamed(t *testing.T, square model.SquareResponse, apiName string) model.SquareModel {
	t.Helper()
	for _, entry := range square.Models {
		if entry.APIName == apiName {
			return entry
		}
	}
	t.Fatalf("model %q missing from %+v", apiName, square.Models)
	return model.SquareModel{}
}

func squareModelByDisplay(t *testing.T, square model.SquareResponse, displayName string) model.SquareModel {
	t.Helper()
	for _, entry := range square.Models {
		if entry.DisplayName == displayName {
			return entry
		}
	}
	t.Fatalf("model %q missing from %+v", displayName, square.Models)
	return model.SquareModel{}
}

func TestPricingEndpointEmptyCatalogueOmitsDefaultGroup(t *testing.T) {
	in := newInstance(t)
	in.register("founder", "a-good-password")

	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", res.Code, res.Body.String())
	}
	square := decode[model.SquareResponse](t, res)
	if len(square.Models) != 0 || len(square.Groups) != 0 {
		t.Fatalf("empty catalogue = %+v, want no models or groups", square)
	}
	if square.DefaultGroup != "" {
		t.Fatalf("default_group = %q, want empty when no group is published", square.DefaultGroup)
	}
	if !strings.Contains(res.Body.String(), `"default_group":""`) {
		t.Fatalf("body = %s, want an empty default_group", res.Body.String())
	}
}

func TestPricingEndpointExposesPublicCatalogueWithoutUpstreamDetails(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	const (
		providerName = "SecretUpstreamCorp"
		baseURL      = "https://secret-upstream.example.invalid/v1"
		apiKey       = "sk-very-secret-key-9876"
	)
	providerID := pricingProvider(t, in, admin, providerName, baseURL, apiKey)

	pricingModel(t, in, admin, map[string]any{
		"provider_id":                providerID,
		"model_id":                   "upstream/secret-model",
		"api_name":                   "public-chat",
		"display_name":               "Public Chat",
		"description":                "A public chat model",
		"enabled":                    true,
		"supports_reasoning":         true,
		"supports_vision":            true,
		"supports_tools":             true,
		"context_window":             128000,
		"max_output_tokens":          8192,
		"pricing_mode":               "per_million",
		"input_price_per_m":          2,
		"output_price_per_m":         10,
		"thinking_price_per_m":       -1,
		"cache_read_price_per_m":     -1,
		"cache_write_price_per_m":    -1,
		"cache_write_1h_price_per_m": -1,
		"price_multiplier":           2,
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id":            providerID,
		"model_id":               "upstream-legacy-model",
		"api_name":               "public-legacy",
		"display_name":           "Public Legacy",
		"enabled":                true,
		"supports_image_gen":     true,
		"pricing_mode":           "legacy",
		"request_weight":         0.5,
		"input_token_weight":     0.002,
		"output_token_weight":    0.006,
		"reasoning_token_weight": 0.004,
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "hidden-upstream", "api_name": "hidden-model",
		"enabled": true, "hidden": true,
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "disabled-upstream", "api_name": "disabled-model",
		"enabled": false,
	})

	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	for _, secret := range []string{
		providerName, baseURL, apiKey, "upstream/secret-model", "upstream-legacy-model",
		"hidden-upstream", "disabled-upstream", providerID,
	} {
		if strings.Contains(body, secret) {
			t.Errorf("public pricing body leaks %q: %s", secret, body)
		}
	}

	square := decode[model.SquareResponse](t, res)
	if square.DefaultGroup != "Default" || square.CurrentGroup != nil {
		t.Fatalf("anonymous group metadata = %q / %+v", square.DefaultGroup, square.CurrentGroup)
	}
	if len(square.Groups) == 0 || square.Groups[0].Name != "Default" || square.Groups[0].BillingMultiplier != 1 {
		t.Fatalf("groups = %+v, want Default at 1x", square.Groups)
	}
	if len(square.Models) != 2 {
		t.Fatalf("anonymous models = %+v, want only the two enabled non-hidden models", square.Models)
	}

	chat := squareModelNamed(t, square, "public-chat")
	if chat.Usable != true || chat.DisplayName != "Public Chat" || chat.Description != "A public chat model" {
		t.Fatalf("chat model = %+v", chat)
	}
	if !chat.SupportsReasoning || !chat.SupportsVision || !chat.SupportsTools || chat.ContextWindow != 128000 || chat.MaxOutputTokens != 8192 {
		t.Fatalf("chat capabilities = %+v", chat.Capabilities)
	}
	wantEndpoints := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}
	if strings.Join(chat.Endpoints, ",") != strings.Join(wantEndpoints, ",") {
		t.Fatalf("chat endpoints = %v, want %v", chat.Endpoints, wantEndpoints)
	}
	if chat.Pricing.Mode != model.PricingPerMillion || chat.Pricing.PerMillion == nil || chat.Pricing.Legacy != nil {
		t.Fatalf("chat pricing = %+v", chat.Pricing)
	}
	if chat.Pricing.Tiered {
		t.Fatal("non-tiered chat model reported as tiered")
	}
	wantPerM := model.PricingQuotePerMillion{
		InputPerM: 4, OutputPerM: 20, ThinkingPerM: 20,
		CacheReadPerM: 4, CacheWritePerM: 4, CacheWrite1hPerM: 4,
	}
	if *chat.Pricing.PerMillion != wantPerM {
		t.Fatalf("chat rates = %+v, want %+v", *chat.Pricing.PerMillion, wantPerM)
	}

	legacy := squareModelNamed(t, square, "public-legacy")
	if legacy.Pricing.Mode != model.PricingLegacy || legacy.Pricing.Legacy == nil || legacy.Pricing.PerMillion != nil {
		t.Fatalf("legacy pricing = %+v", legacy.Pricing)
	}
	wantLegacy := model.PricingQuoteLegacy{Request: 0.5, InputPer1k: 0.002, OutputPer1k: 0.006, ReasoningPer1k: 0.004}
	if *legacy.Pricing.Legacy != wantLegacy {
		t.Fatalf("legacy rates = %+v, want %+v", *legacy.Pricing.Legacy, wantLegacy)
	}
	if !legacy.SupportsImageGen || !strings.Contains(strings.Join(legacy.Endpoints, ","), "/v1/images/generations") {
		t.Fatalf("image model endpoints = %v", legacy.Endpoints)
	}
}

func TestPricingEndpointAccessMatrix(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "another-password")
	set := func(values map[string]string) {
		t.Helper()
		if res := in.do(http.MethodPut, "/api/admin/settings", values, admin); res.Code != http.StatusOK {
			t.Fatalf("save %v: %d %s", values, res.Code, res.Body.String())
		}
	}
	// Defaults: anonymous and signed-in both read it.
	if res := in.do(http.MethodGet, "/api/pricing", nil, nil); res.Code != http.StatusOK {
		t.Fatalf("anonymous with defaults: %d %s", res.Code, res.Body.String())
	}

	// Public closed: anonymous is refused with a code that tells the client to
	// sign in, while a signed-in account keeps the catalogue.
	set(map[string]string{settings.PricingPublic: "false"})
	anon := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if anon.Code != http.StatusForbidden {
		t.Fatalf("anonymous with public off: %d %s, want 403", anon.Code, anon.Body.String())
	}
	if failure := decode[struct{ Error struct{ Code string } }](t, anon); failure.Error.Code != "pricing_login_required" {
		t.Fatalf("anonymous with public off code = %q", failure.Error.Code)
	}
	signed := in.do(http.MethodGet, "/api/pricing", nil, member)
	if signed.Code != http.StatusOK {
		t.Fatalf("signed-in with public off: %d %s", signed.Code, signed.Body.String())
	}
	if square := decode[model.SquareResponse](t, signed); square.CurrentGroup == nil || square.CurrentGroup.Name != "Default" {
		t.Fatalf("signed-in current group = %+v", square.CurrentGroup)
	}

	// Square disabled: both anonymous and signed-in get 404.
	set(map[string]string{settings.PricingEnabled: "false"})
	for name, who := range map[string]*session{"anonymous": nil, "signed-in": member} {
		res := in.do(http.MethodGet, "/api/pricing", nil, who)
		if res.Code != http.StatusNotFound {
			t.Fatalf("%s with square disabled: %d %s, want 404", name, res.Code, res.Body.String())
		}
		if failure := decode[struct{ Error struct{ Code string } }](t, res); failure.Error.Code != "pricing_disabled" {
			t.Fatalf("%s with square disabled code = %q, want pricing_disabled", name, failure.Error.Code)
		}
	}

	// Re-enabled with public on again: anonymous reads it once more.
	set(map[string]string{settings.PricingEnabled: "true", settings.PricingPublic: "true"})
	if res := in.do(http.MethodGet, "/api/pricing", nil, nil); res.Code != http.StatusOK {
		t.Fatalf("anonymous after re-enable: %d %s", res.Code, res.Body.String())
	}
}

func TestPricingEndpointUsesSignedInGroupMultiplierAndVisibility(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	slow := in.register("slowuser", "another-password")
	zero := in.register("zerouser", "another-password")

	ctx := context.Background()
	groups := group.NewStore(in.db)
	slowGroup, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "Slow", BillingMultiplier: 0.25, AllowAllModels: false,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	zeroGroup, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "ZeroMult", AllowAllModels: false,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	unrelatedGroup, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "Unrelated", BillingMultiplier: 0.5, AllowAllModels: false,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = unrelatedGroup
	// Stored rows from before the clamp can carry a non-positive multiplier;
	// billing treats them as 1x and so must the square.
	if _, err := in.db.Exec(ctx, "UPDATE user_groups SET billing_multiplier = ? WHERE id = ?", 0, zeroGroup.ID); err != nil {
		t.Fatal(err)
	}
	defaultGroup, err := groups.Default(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []struct {
		session *session
		group   string
	}{{slow, slowGroup.ID}, {zero, zeroGroup.ID}} {
		res := in.do(http.MethodPatch, "/api/admin/users/"+who.session.userID, map[string]any{"group_id": who.group}, admin)
		if res.Code != http.StatusOK {
			t.Fatalf("move user to group: %d %s", res.Code, res.Body.String())
		}
	}

	providerID := pricingProvider(t, in, admin, "Upstream", "https://api.example.com/v1", "sk-key-0123")
	provider2 := pricingProvider(t, in, admin, "Second", "https://api2.example.com/v1", "sk-key-4567")

	grants := func(entries ...[2]string) []map[string]string {
		out := make([]map[string]string, 0, len(entries))
		for _, entry := range entries {
			out = append(out, map[string]string{"group_id": entry[0], "access": entry[1]})
		}
		return out
	}
	// shared: both groups use it. view-only: Slow can see but not use it.
	// private: only the default group is granted it.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "upstream-shared", "api_name": "shared",
		"enabled": true, "pricing_mode": "per_million", "input_price_per_m": 4, "output_price_per_m": 8,
		"group_grants": grants([2]string{defaultGroup.ID, "use"}, [2]string{slowGroup.ID, "use"}, [2]string{zeroGroup.ID, "use"}),
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "upstream-view", "api_name": "slow-view",
		"display_name": "Slow View",
		"enabled":      true,
		"group_grants": grants([2]string{defaultGroup.ID, "use"}, [2]string{slowGroup.ID, "view"}),
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "upstream-private", "api_name": "private",
		"enabled":      true,
		"group_grants": grants([2]string{defaultGroup.ID, "use"}),
	})
	// Two rows with the same upstream id: one usable, one view-only for Slow.
	// The view-only row must not qualify the usable row's advertised id,
	// matching the claims rule /api/models and /v1/models use.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "shared-upstream",
		"enabled":      true,
		"group_grants": grants([2]string{slowGroup.ID, "use"}),
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": provider2, "model_id": "shared-upstream",
		"enabled":      true,
		"group_grants": grants([2]string{slowGroup.ID, "view"}),
	})

	slowRes := in.do(http.MethodGet, "/api/pricing", nil, slow)
	if slowRes.Code != http.StatusOK {
		t.Fatalf("slow pricing: %d %s", slowRes.Code, slowRes.Body.String())
	}
	slowSquare := decode[model.SquareResponse](t, slowRes)
	if slowSquare.CurrentGroup == nil || slowSquare.CurrentGroup.Name != "Slow" || slowSquare.CurrentGroup.BillingMultiplier != 0.25 {
		t.Fatalf("slow current group = %+v", slowSquare.CurrentGroup)
	}
	multipliers := map[string]float64{}
	for _, entry := range slowSquare.Groups {
		multipliers[entry.Name] = entry.BillingMultiplier
	}
	if multipliers["Slow"] != 0.25 || multipliers["ZeroMult"] != 1 || multipliers["Default"] != 1 {
		t.Fatalf("group multipliers = %+v", multipliers)
	}
	if _, ok := multipliers["Unrelated"]; ok {
		t.Fatalf("unrelated group was published: %+v", multipliers)
	}
	shared := squareModelNamed(t, slowSquare, "shared")
	if !shared.Usable {
		t.Fatalf("shared model not usable: %+v", shared)
	}
	viewOnly := squareModelByDisplay(t, slowSquare, "Slow View")
	if viewOnly.Usable {
		t.Fatalf("view-only model reported usable: %+v", viewOnly)
	}
	if viewOnly.APIName != "" {
		t.Fatalf("view-only row exposes a copyable api_name %q: %+v", viewOnly.APIName, viewOnly)
	}
	if viewOnly.Pricing.Mode != model.PricingLegacy || viewOnly.Pricing.Legacy == nil {
		t.Fatalf("view-only row lost its pricing: %+v", viewOnly.Pricing)
	}
	for _, entry := range slowSquare.Models {
		if entry.APIName == "private" {
			t.Fatal("a model Slow has no grant for appeared in Slow's square")
		}
	}
	// The usable row keeps the bare upstream id; counting the view-only row as
	// a claim would have qualified it with a row-id tail. Every usable row has
	// a unique copyable ref and view-only rows have none.
	primary := squareModelNamed(t, slowSquare, "shared-upstream")
	if !primary.Usable {
		t.Fatalf("usable shared-upstream row = %+v", primary)
	}
	copyable := map[string]bool{}
	for _, entry := range slowSquare.Models {
		if !entry.Usable {
			if entry.APIName != "" {
				t.Fatalf("view-only row exposes api_name %q: %+v", entry.APIName, entry)
			}
			continue
		}
		if entry.APIName == "" {
			t.Fatalf("usable row lacks api_name: %+v", entry)
		}
		if copyable[entry.APIName] {
			t.Fatalf("duplicate copyable api_name %q", entry.APIName)
		}
		copyable[entry.APIName] = true
	}
	if got := strings.Count(slowRes.Body.String(), `"api_name":"shared-upstream"`); got != 1 {
		t.Fatalf("body advertises shared-upstream %d times, want only the usable row: %s", got, slowRes.Body.String())
	}

	zeroRes := in.do(http.MethodGet, "/api/pricing", nil, zero)
	if zeroRes.Code != http.StatusOK {
		t.Fatalf("zero multiplier pricing: %d %s", zeroRes.Code, zeroRes.Body.String())
	}
	zeroSquare := decode[model.SquareResponse](t, zeroRes)
	if zeroSquare.CurrentGroup == nil || zeroSquare.CurrentGroup.Name != "ZeroMult" || zeroSquare.CurrentGroup.BillingMultiplier != 1 {
		t.Fatalf("zero multiplier current group = %+v", zeroSquare.CurrentGroup)
	}
}

// Policy: an unaliased model's public identity falls back to its upstream
// model id, matching /api/models and /v1/models. Operators who want the
// upstream id private set api_name (and display_name). Providers and their
// addresses or credentials are never part of the square DTO.
func TestPricingEndpointUnaliasedModelFallsBackToModelIDAsPublicIdentity(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	const (
		providerName = "SecretUpstreamCorp"
		baseURL      = "https://secret-upstream.example.invalid/v1"
		apiKey       = "sk-very-secret-key-9876"
	)
	providerID := pricingProvider(t, in, admin, providerName, baseURL, apiKey)
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "vendor/public-model-id",
		"display_name": "Friendly Display", "enabled": true,
	})

	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", res.Code, res.Body.String())
	}
	square := decode[model.SquareResponse](t, res)
	entry := squareModelNamed(t, square, "vendor/public-model-id")
	if entry.DisplayName != "Friendly Display" || !entry.Usable {
		t.Fatalf("unaliased model = %+v", entry)
	}
	body := res.Body.String()
	for _, secret := range []string{
		providerName, baseURL, apiKey, providerID,
		"\"provider_id\"", "\"provider_name\"", "\"provider_kind\"", "\"base_url\"", "\"model_id\"", "\"route_to_id\"",
	} {
		if strings.Contains(body, secret) {
			t.Errorf("public pricing body leaks %q: %s", secret, body)
		}
	}
}

func TestPricingEndpointAnonymousHonoursDefaultGroupVisibility(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	ctx := context.Background()
	groups := group.NewStore(in.db)
	defaultGroup, err := groups.Default(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	allowAll := false
	if _, err := groups.Update(ctx, nil, defaultGroup.ID, group.Update{AllowAllModels: &allowAll}); err != nil {
		t.Fatal(err)
	}
	other, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "Other", BillingMultiplier: 0.5, AllowAllModels: false,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	providerID := pricingProvider(t, in, admin, "Upstream", "https://api.example.com/v1", "sk-key-0123")
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "granted-use", "api_name": "visible-use",
		"display_name": "Visible Use", "enabled": true,
		"group_grants": []map[string]string{{"group_id": defaultGroup.ID, "access": "use"}},
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "granted-view", "api_name": "view-name",
		"display_name": "Visible View", "enabled": true,
		"group_grants": []map[string]string{{"group_id": defaultGroup.ID, "access": "view"}},
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "denied", "api_name": "denied",
		"display_name": "Denied", "enabled": true,
		"group_grants": []map[string]string{{"group_id": other.ID, "access": "use"}},
	})

	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", res.Code, res.Body.String())
	}
	square := decode[model.SquareResponse](t, res)
	if len(square.Models) != 2 {
		t.Fatalf("anonymous models = %+v, want only the default group's two granted rows", square.Models)
	}
	usable := squareModelNamed(t, square, "visible-use")
	if !usable.Usable {
		t.Fatalf("granted use row = %+v", usable)
	}
	view := squareModelByDisplay(t, square, "Visible View")
	if view.Usable || view.APIName != "" {
		t.Fatalf("granted view row = %+v, want usable=false and no copyable ref", view)
	}
	for _, entry := range square.Models {
		if entry.DisplayName == "Denied" {
			t.Fatal("a model the default group has no grant for appeared anonymously")
		}
	}
	names := make([]string, 0, len(square.Groups))
	for _, g := range square.Groups {
		names = append(names, g.Name)
	}
	if len(names) != 1 || names[0] != "Default" {
		t.Fatalf("anonymous groups = %+v, want only Default (Other's grant is on a hidden model)", square.Groups)
	}
}

func TestPricingEndpointOmitsUnrelatedGroupsForAnonymous(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	ctx := context.Background()
	groups := group.NewStore(in.db)
	defaultGroup, err := groups.Default(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	createGroup := func(name string, multiplier float64) group.Group {
		t.Helper()
		created, err := groups.Create(ctx, nil, group.CreateInput{
			Name: name, BillingMultiplier: multiplier, AllowAllModels: false,
			APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	slow := createGroup("Slow", 0.25)
	hiddenGroup := createGroup("HiddenGroup", 0.75)
	createGroup("Unrelated", 0.5)

	providerID := pricingProvider(t, in, admin, "Upstream", "https://api.example.com/v1", "sk-key-0123")
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "shared", "api_name": "shared",
		"display_name": "Shared", "enabled": true,
		"group_grants": []map[string]string{
			{"group_id": defaultGroup.ID, "access": "use"},
			{"group_id": slow.ID, "access": "use"},
		},
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "visible-2", "api_name": "visible-2",
		"display_name": "Visible Two", "enabled": true,
		"group_grants": []map[string]string{{"group_id": defaultGroup.ID, "access": "use"}},
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "hidden-one", "api_name": "hidden-one",
		"display_name": "Hidden One", "enabled": true, "hidden": true,
		"group_grants": []map[string]string{
			{"group_id": defaultGroup.ID, "access": "use"},
			{"group_id": hiddenGroup.ID, "access": "use"},
		},
	})

	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", res.Code, res.Body.String())
	}
	square := decode[model.SquareResponse](t, res)
	if len(square.Models) != 2 {
		t.Fatalf("anonymous models = %+v, want shared and visible-2", square.Models)
	}
	got := map[string]float64{}
	for _, g := range square.Groups {
		got[g.Name] = g.BillingMultiplier
	}
	if len(got) != 2 || got["Default"] != 1 || got["Slow"] != 0.25 {
		t.Fatalf("anonymous groups = %+v, want only Default and Slow", square.Groups)
	}
	for _, name := range []string{"Unrelated", "HiddenGroup"} {
		if _, ok := got[name]; ok {
			t.Fatalf("unrelated group %q was published: %+v", name, square.Groups)
		}
	}
}

func TestPricingEndpointIncludesSignedInAdminsOwnGroupInPublishedGroups(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	ctx := context.Background()
	groups := group.NewStore(in.db)
	adminGroup, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "Staff", BillingMultiplier: 0.3, AllowAllModels: false,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := in.do(http.MethodPatch, "/api/admin/users/"+admin.userID, map[string]any{"group_id": adminGroup.ID}, admin); res.Code != http.StatusOK {
		t.Fatalf("move admin to grant-less group: %d %s", res.Code, res.Body.String())
	}

	providerID := pricingProvider(t, in, admin, "Upstream", "https://api.example.com/v1", "sk-key-0123")
	// No group grants at all: Staff reaches no listed model, but the
	// administrator still sees the catalogue and must also see its own group.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "visible-admin", "api_name": "visible-admin",
		"display_name": "Visible Admin", "enabled": true, "group_grants": []map[string]string{},
	})

	res := in.do(http.MethodGet, "/api/pricing", nil, admin)
	if res.Code != http.StatusOK {
		t.Fatalf("admin pricing: %d %s", res.Code, res.Body.String())
	}
	square := decode[model.SquareResponse](t, res)
	if square.CurrentGroup == nil || square.CurrentGroup.Name != "Staff" || square.CurrentGroup.BillingMultiplier != 0.3 {
		t.Fatalf("admin current group = %+v", square.CurrentGroup)
	}
	if len(square.Models) != 1 || square.Models[0].APIName != "visible-admin" {
		t.Fatalf("admin models = %+v", square.Models)
	}
	if !reflect.DeepEqual(square.Models[0].GroupNames, []string{"Default", "Staff"}) {
		t.Fatalf("admin model group_names = %v, want [Default Staff]", square.Models[0].GroupNames)
	}
	counts := map[string]int{}
	multipliers := map[string]float64{}
	for _, g := range square.Groups {
		counts[g.Name]++
		multipliers[g.Name] = g.BillingMultiplier
	}
	if counts["Staff"] != 1 || multipliers["Staff"] != 0.3 {
		t.Fatalf("published groups = %+v, want Staff once at 0.3", square.Groups)
	}
	if counts["Default"] != 1 || multipliers["Default"] != 1 {
		t.Fatalf("published groups = %+v, want Default once at 1", square.Groups)
	}
}

func TestPricingEndpointExposesResolvedPricingTiers(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	providerID := pricingProvider(t, in, admin, "Upstream", "https://api.example.com/v1", "sk-key-0123")
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "tiered-upstream", "api_name": "tiered-public",
		"display_name": "Tiered", "enabled": true,
		"pricing_mode": "per_million", "input_price_per_m": 10, "output_price_per_m": 20,
		"thinking_price_per_m": -1, "cache_read_price_per_m": -1,
		"cache_write_price_per_m": -1, "cache_write_1h_price_per_m": -1,
		"request_price": 0.5, "price_multiplier": 0.5, "pricing_tier_mode": "flat",
		"pricing_tiers": []map[string]any{
			{
				"up_to_tokens": 200000, "input_price_per_m": 10, "output_price_per_m": 20,
				"thinking_price_per_m": -1, "cache_read_price_per_m": -1,
				"cache_write_price_per_m": -1, "cache_write_1h_price_per_m": -1, "multiplier": 1,
			},
			{
				"up_to_tokens": 0, "input_price_per_m": 2, "output_price_per_m": 4,
				"thinking_price_per_m": -1, "cache_read_price_per_m": -1,
				"cache_write_price_per_m": -1, "cache_write_1h_price_per_m": -1, "multiplier": 0.25,
			},
		},
	})
	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", res.Code, res.Body.String())
	}
	entry := squareModelNamed(t, decode[model.SquareResponse](t, res), "tiered-public")
	if !entry.Pricing.Tiered || entry.Pricing.TierMode != model.TierModeFlat {
		t.Fatalf("tier flags = %v / %q", entry.Pricing.Tiered, entry.Pricing.TierMode)
	}
	wantTiers := []model.PricingQuoteTier{
		{
			UpToTokens:     200000,
			InputPricePerM: 5, OutputPricePerM: 10, ThinkingPricePerM: 10,
			CacheReadPricePerM: 5, CacheWritePricePerM: 5, CacheWrite1hPricePerM: 5,
			RequestPrice: 0.25, Multiplier: 0.5,
		},
		{
			UpToTokens:     0,
			InputPricePerM: 0.25, OutputPricePerM: 0.5, ThinkingPricePerM: 0.5,
			CacheReadPricePerM: 0.25, CacheWritePricePerM: 0.25, CacheWrite1hPricePerM: 0.25,
			RequestPrice: 0.0625, Multiplier: 0.125,
		},
	}
	if !reflect.DeepEqual(entry.Pricing.Tiers, wantTiers) {
		t.Fatalf("tiers = %+v, want %+v", entry.Pricing.Tiers, wantTiers)
	}
	if entry.Pricing.PerMillion == nil || entry.Pricing.PerMillion.InputPerM != 5 || entry.Pricing.PerMillion.OutputPerM != 10 {
		t.Fatalf("scalar first-bracket rates = %+v in %+v", entry.Pricing.PerMillion, entry.Pricing)
	}
}

func TestPricingEndpointImageEndpointsRequireOpenAIProvider(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	providerID := pricingProviderKind(t, in, admin, "Claude", "anthropic", "https://api.anthropic.com", "sk-ant-key-0123")
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "claude-image", "api_name": "claude-image",
		"display_name": "Claude Image", "enabled": true, "supports_image_gen": true,
	})
	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", res.Code, res.Body.String())
	}
	entry := squareModelNamed(t, decode[model.SquareResponse](t, res), "claude-image")
	if !entry.SupportsImageGen {
		t.Fatalf("image capability missing: %+v", entry)
	}
	want := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}
	if !reflect.DeepEqual(entry.Endpoints, want) {
		t.Fatalf("anthropic image endpoints = %v, want %v", entry.Endpoints, want)
	}
}
func TestPricingEndpointRoutedModelsUseTargetProviderKind(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	openAI := pricingProviderKind(t, in, admin, "OpenAI Provider", "openai", "https://openai.example/v1", "sk-openai-0123")
	anthropic := pricingProviderKind(t, in, admin, "Anthropic Provider", "anthropic", "https://anthropic.example", "sk-anth-0123")
	disabledRes := in.do(http.MethodPost, "/api/admin/providers", map[string]any{
		"name": "Disabled Provider", "kind": "openai", "base_url": "https://disabled.example/v1", "api_key": "sk-disabled-0123", "enabled": false,
	}, admin)
	if disabledRes.Code != http.StatusCreated {
		t.Fatalf("create disabled provider: %d %s", disabledRes.Code, disabledRes.Body.String())
	}
	disabled := decode[struct{ Provider struct{ ID string } }](t, disabledRes).Provider.ID

	anthTarget := pricingModel(t, in, admin, map[string]any{
		"provider_id": anthropic, "model_id": "hidden-anth-target", "display_name": "Hidden Anthropic Target",
		"enabled": true, "hidden": true, "supports_image_gen": true,
	})
	openTarget := pricingModel(t, in, admin, map[string]any{
		"provider_id": openAI, "model_id": "hidden-open-target", "display_name": "Hidden OpenAI Target",
		"enabled": true, "hidden": true, "supports_image_gen": true,
	})
	disabledTarget := pricingModel(t, in, admin, map[string]any{
		"provider_id": disabled, "model_id": "hidden-disabled-target", "display_name": "Hidden Disabled Target",
		"enabled": true, "hidden": true, "supports_image_gen": true,
	})
	disabledModelTarget := pricingModel(t, in, admin, map[string]any{
		"provider_id": openAI, "model_id": "hidden-disabled-model-target", "display_name": "Hidden Disabled Model Target",
		"enabled": false, "hidden": true, "supports_image_gen": true,
	})

	// (1) OpenAI route row -> Anthropic target (target supports image generation).
	pricingModel(t, in, admin, map[string]any{
		"provider_id": openAI, "model_id": "route-openai-to-anthropic", "api_name": "route-openai-to-anthropic",
		"display_name": "Route OpenAI to Anthropic", "enabled": true, "supports_image_gen": true, "route_to_id": anthTarget,
	})
	// (2) Anthropic route row -> OpenAI target.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": anthropic, "model_id": "route-anthropic-to-openai", "api_name": "route-anthropic-to-openai",
		"display_name": "Route Anthropic to OpenAI", "enabled": true, "supports_image_gen": true, "route_to_id": openTarget,
	})
	// (4) Route row without image capability stays chat-only even to an OpenAI target.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": openAI, "model_id": "route-no-image-capability", "api_name": "route-no-image-capability",
		"display_name": "Route No Image Capability", "enabled": true, "route_to_id": openTarget,
	})
	// (5) Route to a disabled provider's target must not 500, and must not
	// claim any callable endpoint.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": anthropic, "model_id": "route-to-disabled-provider", "api_name": "route-to-disabled-provider",
		"display_name": "Route to Disabled Provider", "enabled": true, "supports_image_gen": true, "route_to_id": disabledTarget,
	})
	// (6) Route to a disabled target model must not claim callable endpoints,
	// even though the listed row is enabled behind an enabled provider.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": anthropic, "model_id": "route-to-disabled-model", "api_name": "route-to-disabled-model",
		"display_name": "Route to Disabled Model", "enabled": true, "supports_image_gen": true, "route_to_id": disabledModelTarget,
	})
	// (3) Non-routed rows keep their own provider behaviour.
	pricingModel(t, in, admin, map[string]any{
		"provider_id": openAI, "model_id": "plain-openai-image", "api_name": "plain-openai-image",
		"display_name": "Plain OpenAI Image", "enabled": true, "supports_image_gen": true,
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": anthropic, "model_id": "plain-anthropic-image", "api_name": "plain-anthropic-image",
		"display_name": "Plain Anthropic Image", "enabled": true, "supports_image_gen": true,
	})

	res := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("anonymous pricing with routed models: %d %s", res.Code, res.Body.String())
	}
	square := decode[model.SquareResponse](t, res)
	wantChat := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}
	wantImage := append(append([]string{}, wantChat...), "/v1/images/generations", "/v1/images/edits")
	cases := []struct {
		apiName string
		want    []string
	}{
		{"route-openai-to-anthropic", wantChat},
		{"route-anthropic-to-openai", wantImage},
		{"route-no-image-capability", wantChat},
		{"route-to-disabled-provider", []string{}},
		{"route-to-disabled-model", []string{}},
		{"plain-openai-image", wantImage},
		{"plain-anthropic-image", wantChat},
	}
	if len(square.Models) != len(cases) {
		t.Fatalf("models = %+v, want %d listed route/plain rows (hidden targets excluded)", square.Models, len(cases))
	}
	for _, tc := range cases {
		entry := squareModelNamed(t, square, tc.apiName)
		if !reflect.DeepEqual(entry.Endpoints, tc.want) {
			t.Errorf("%s endpoints = %v, want %v", tc.apiName, entry.Endpoints, tc.want)
		}
		if len(tc.want) == 0 {
			if entry.Pricing.ImageRequestPrice != nil {
				t.Errorf("%s image_request_price = %v, want omitted on an uncallable route", tc.apiName, *entry.Pricing.ImageRequestPrice)
			}
		}
	}
	body := res.Body.String()
	var raw struct {
		Models []struct {
			APIName   string          `json:"api_name"`
			Endpoints json.RawMessage `json:"endpoints"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("decode raw pricing body: %v", err)
	}
	for _, entry := range raw.Models {
		if entry.APIName == "route-to-disabled-provider" || entry.APIName == "route-to-disabled-model" {
			if string(entry.Endpoints) != "[]" {
				t.Errorf("%s raw endpoints = %s, want []", entry.APIName, entry.Endpoints)
			}
		}
	}
	for _, secret := range []string{
		"hidden-anth-target", "hidden-open-target", "hidden-disabled-target", "hidden-disabled-model-target",
		"Hidden Anthropic Target", "Hidden OpenAI Target", "Hidden Disabled Target", "Hidden Disabled Model Target",
		anthropic, openAI, disabled,
	} {
		if strings.Contains(body, secret) {
			t.Errorf("pricing body leaks target/provider detail %q: %s", secret, body)
		}
	}
}
func TestPricingEndpointModelGroupNamesFollowPublishedGroups(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	slowUser := in.register("slowuser", "another-password")
	ctx := context.Background()
	groups := group.NewStore(in.db)
	slowGroup, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "Slow", BillingMultiplier: 0.5, AllowAllModels: false, SortOrder: 2,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	viewers, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "Viewers", BillingMultiplier: 0.8, AllowAllModels: false, SortOrder: 1,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := groups.Create(ctx, nil, group.CreateInput{
		Name: "Other", BillingMultiplier: 0.7, AllowAllModels: false, SortOrder: 3,
		APIAccess: true, AllowStats: true, AllowDeleteConversations: true, AllowTerminal: true, ShowExpiry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := in.do(http.MethodPatch, "/api/admin/users/"+slowUser.userID, map[string]any{"group_id": slowGroup.ID}, admin); res.Code != http.StatusOK {
		t.Fatalf("move user to slow group: %d %s", res.Code, res.Body.String())
	}

	providerID := pricingProvider(t, in, admin, "Upstream", "https://api.example.com/v1", "sk-key-0123")
	grants := func(entries ...[2]string) []map[string]string {
		out := make([]map[string]string, 0, len(entries))
		for _, entry := range entries {
			out = append(out, map[string]string{"group_id": entry[0], "access": entry[1]})
		}
		return out
	}
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "public-a", "api_name": "public-a",
		"display_name": "Public A", "enabled": true,
		"group_grants": grants([2]string{viewers.ID, "view"}, [2]string{slowGroup.ID, "use"}),
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "tiered-t", "api_name": "tiered-t",
		"display_name": "Tiered T", "enabled": true,
		"group_grants": grants([2]string{slowGroup.ID, "view"}),
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "img-openai", "api_name": "img-openai",
		"display_name": "Image OpenAI", "enabled": true, "supports_image_gen": true,
		"group_grants": []map[string]string{},
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "hidden-model", "api_name": "hidden-model",
		"display_name": "Hidden Model", "enabled": true, "hidden": true,
		"group_grants": grants([2]string{other.ID, "use"}),
	})

	anonRes := in.do(http.MethodGet, "/api/pricing", nil, nil)
	if anonRes.Code != http.StatusOK {
		t.Fatalf("anonymous pricing: %d %s", anonRes.Code, anonRes.Body.String())
	}
	anon := decode[model.SquareResponse](t, anonRes)
	if len(anon.Models) != 3 {
		t.Fatalf("anonymous models = %+v, want public-a, tiered-t, img-openai", anon.Models)
	}
	wantNames := map[string][]string{
		"public-a":   {"Default", "Viewers", "Slow"},
		"tiered-t":   {"Default", "Slow"},
		"img-openai": {"Default"},
	}
	for apiName, want := range wantNames {
		entry := squareModelNamed(t, anon, apiName)
		if !reflect.DeepEqual(entry.GroupNames, want) {
			t.Errorf("%s group_names = %v, want %v", apiName, entry.GroupNames, want)
		}
	}
	var anonGroups []string
	for _, g := range anon.Groups {
		anonGroups = append(anonGroups, g.Name)
	}
	if !reflect.DeepEqual(anonGroups, []string{"Default", "Viewers", "Slow"}) {
		t.Fatalf("anonymous groups = %v, want [Default Viewers Slow] (Other reaches only a hidden model)", anonGroups)
	}

	slowRes := in.do(http.MethodGet, "/api/pricing", nil, slowUser)
	if slowRes.Code != http.StatusOK {
		t.Fatalf("slow member pricing: %d %s", slowRes.Code, slowRes.Body.String())
	}
	slowSquare := decode[model.SquareResponse](t, slowRes)
	if len(slowSquare.Models) != 2 {
		t.Fatalf("slow models = %+v, want public-a and view-only tiered-t", slowSquare.Models)
	}
	publicA := squareModelNamed(t, slowSquare, "public-a")
	if !publicA.Usable || !reflect.DeepEqual(publicA.GroupNames, []string{"Default", "Viewers", "Slow"}) {
		t.Fatalf("slow public-a = %+v, want usable with groups [Default Viewers Slow]", publicA)
	}
	viewRow := squareModelByDisplay(t, slowSquare, "Tiered T")
	if viewRow.Usable || viewRow.APIName != "" {
		t.Fatalf("slow tiered-t = %+v, want view-only without copyable ref", viewRow)
	}
	if !reflect.DeepEqual(viewRow.GroupNames, []string{"Default", "Slow"}) {
		t.Fatalf("view-only group_names = %v, want [Default Slow]", viewRow.GroupNames)
	}
}
