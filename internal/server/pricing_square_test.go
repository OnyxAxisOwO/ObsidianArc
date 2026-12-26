package server

import (
	"net/http"
	"testing"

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
