package server

import (
	"context"
	"net/http"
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
	res := in.do(http.MethodPost, "/api/admin/providers", map[string]any{
		"name": name, "kind": "openai", "base_url": baseURL, "api_key": apiKey,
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
		"group_grants": grants([2]string{defaultGroup.ID, "use"}, [2]string{slowGroup.ID, "use"}),
	})
	pricingModel(t, in, admin, map[string]any{
		"provider_id": providerID, "model_id": "upstream-view", "api_name": "slow-view",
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
	shared := squareModelNamed(t, slowSquare, "shared")
	if !shared.Usable {
		t.Fatalf("shared model not usable: %+v", shared)
	}
	viewOnly := squareModelNamed(t, slowSquare, "slow-view")
	if viewOnly.Usable {
		t.Fatalf("view-only model reported usable: %+v", viewOnly)
	}
	for _, entry := range slowSquare.Models {
		if entry.APIName == "private" {
			t.Fatal("a model Slow has no grant for appeared in Slow's square")
		}
	}
	// The usable row keeps the bare upstream id; counting the view-only row as
	// a claim would have qualified it with a row-id tail.
	primary := squareModelNamed(t, slowSquare, "shared-upstream")
	if !primary.Usable {
		t.Fatalf("usable shared-upstream row = %+v", primary)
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
