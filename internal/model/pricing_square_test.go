package model

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/provider"
)

// simulatedAudioCapabilities stands in for #73's optional Capabilities method
// so this branch can exercise the audio endpoints and quote without its fields.
type simulatedAudioCapabilities struct {
	speech        bool
	transcription bool
}

func (s simulatedAudioCapabilities) AudioCapabilities() (speech, transcription bool) {
	return s.speech, s.transcription
}

func TestPricingQuotePerMillionResolvesInheritedRatesAndMultipliers(t *testing.T) {
	model := Model{
		Pricing: Pricing{
			PricingMode:           PricingPerMillion,
			InputPricePerM:        2,
			OutputPricePerM:       10,
			ThinkingPricePerM:     -1,
			CacheReadPricePerM:    -1,
			CacheWritePricePerM:   -1,
			CacheWrite1hPricePerM: -1,
			RequestPrice:          0.5,
			PriceMultiplier:       2,
			PricingTierMode:       TierModeFlat,
		},
	}
	quote := quotePricing(model)
	if quote.Mode != PricingPerMillion || quote.PerMillion == nil || quote.Legacy != nil {
		t.Fatalf("quote = %+v, want a per_million quote", quote)
	}
	want := PricingQuotePerMillion{
		InputPerM: 4, OutputPerM: 20, ThinkingPerM: 20,
		CacheReadPerM: 4, CacheWritePerM: 4, CacheWrite1hPerM: 4,
		RequestPrice: 1,
	}
	if *quote.PerMillion != want {
		t.Fatalf("quote = %+v, want %+v", *quote.PerMillion, want)
	}
	if quote.Tiered || len(quote.Tiers) != 0 {
		t.Fatalf("non-tiered model reported tiers: %+v", quote)
	}
}

func TestPricingQuotePerMillionUsesExplicitRatesAndFirstTier(t *testing.T) {
	model := Model{
		Pricing: Pricing{
			PricingMode:           PricingPerMillion,
			InputPricePerM:        10,
			OutputPricePerM:       20,
			ThinkingPricePerM:     30,
			CacheReadPricePerM:    1,
			CacheWritePricePerM:   2,
			CacheWrite1hPricePerM: 3,
			PriceMultiplier:       0.5,
			PricingTierMode:       TierModeProgressive,
			PricingTiers: []PricingTier{
				{UpToTokens: 32000, InputPricePerM: 5, OutputPricePerM: 8, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 2},
				{UpToTokens: 0, InputPricePerM: 30, OutputPricePerM: 40, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
			},
		},
	}
	quote := quotePricing(model)
	if quote.Mode != PricingPerMillion || quote.PerMillion == nil {
		t.Fatalf("quote = %+v, want a per_million quote", quote)
	}
	if !quote.Tiered || quote.TierMode != TierModeProgressive {
		t.Fatalf("tier flags = %v / %q, want true / progressive", quote.Tiered, quote.TierMode)
	}
	// The scalar per_million fields remain the first bracket for older
	// readers: its input and output replace the base rates, its own multiplier
	// and the model's multiplier apply, while explicit model rates for
	// thinking and caches win over the tier's inherit markers.
	want := PricingQuotePerMillion{
		InputPerM: 5, OutputPerM: 8, ThinkingPerM: 30,
		CacheReadPerM: 1, CacheWritePerM: 2, CacheWrite1hPerM: 3,
		RequestPrice: 0,
	}
	if *quote.PerMillion != want {
		t.Fatalf("quote = %+v, want %+v", *quote.PerMillion, want)
	}
	if len(quote.Tiers) != 2 {
		t.Fatalf("tiers = %+v, want 2 resolved brackets", quote.Tiers)
	}
	wantTiers := []PricingQuoteTier{
		{
			UpToTokens:     32000,
			InputPricePerM: 5, OutputPricePerM: 8, ThinkingPricePerM: 30,
			CacheReadPricePerM: 1, CacheWritePricePerM: 2, CacheWrite1hPricePerM: 3,
			RequestPrice: 0, Multiplier: 1,
		},
		{
			UpToTokens:     0,
			InputPricePerM: 15, OutputPricePerM: 20, ThinkingPricePerM: 15,
			CacheReadPricePerM: 0.5, CacheWritePricePerM: 1, CacheWrite1hPricePerM: 1.5,
			RequestPrice: 0, Multiplier: 0.5,
		},
	}
	if !reflect.DeepEqual(quote.Tiers, wantTiers) {
		t.Fatalf("tiers = %+v, want %+v", quote.Tiers, wantTiers)
	}
}

func TestPricingQuoteTiersResolveEveryBracketWithInheritanceAndDecliningMultiplier(t *testing.T) {
	model := Model{
		Pricing: Pricing{
			PricingMode:           PricingPerMillion,
			InputPricePerM:        10,
			OutputPricePerM:       20,
			ThinkingPricePerM:     -1,
			CacheReadPricePerM:    -1,
			CacheWritePricePerM:   -1,
			CacheWrite1hPricePerM: -1,
			RequestPrice:          0.5,
			PriceMultiplier:       0.5,
			PricingTierMode:       TierModeFlat,
			PricingTiers: []PricingTier{
				{UpToTokens: 200000, InputPricePerM: 10, OutputPricePerM: 20, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 1},
				{UpToTokens: 0, InputPricePerM: 2, OutputPricePerM: 4, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 0.25},
			},
		},
	}
	quote := quotePricing(model)
	if !quote.Tiered || quote.TierMode != TierModeFlat {
		t.Fatalf("tier flags = %v / %q, want true / flat", quote.Tiered, quote.TierMode)
	}
	want := []PricingQuoteTier{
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
	if !reflect.DeepEqual(quote.Tiers, want) {
		t.Fatalf("tiers = %+v, want %+v", quote.Tiers, want)
	}
}

func TestPricingQuoteProgressiveTiersMatchCalculateCost(t *testing.T) {
	model := Model{
		Pricing: Pricing{
			PricingMode:           PricingPerMillion,
			InputPricePerM:        10,
			OutputPricePerM:       20,
			ThinkingPricePerM:     -1,
			CacheReadPricePerM:    -1,
			CacheWritePricePerM:   -1,
			CacheWrite1hPricePerM: -1,
			PriceMultiplier:       1,
			PricingTierMode:       TierModeProgressive,
			PricingTiers: []PricingTier{
				{UpToTokens: 100000, InputPricePerM: 1, OutputPricePerM: 4, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
				{UpToTokens: 0, InputPricePerM: 3, OutputPricePerM: 12, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
			},
		},
	}
	quote := quotePricing(model)
	wantTiers := []PricingQuoteTier{
		{
			UpToTokens:     100000,
			InputPricePerM: 1, OutputPricePerM: 4, ThinkingPricePerM: 4,
			CacheReadPricePerM: 1, CacheWritePricePerM: 1, CacheWrite1hPricePerM: 1,
			RequestPrice: 0, Multiplier: 1,
		},
		{
			UpToTokens:     0,
			InputPricePerM: 3, OutputPricePerM: 12, ThinkingPricePerM: 12,
			CacheReadPricePerM: 3, CacheWritePricePerM: 3, CacheWrite1hPricePerM: 3,
			RequestPrice: 0, Multiplier: 1,
		},
	}
	if !reflect.DeepEqual(quote.Tiers, wantTiers) {
		t.Fatalf("tiers = %+v, want %+v", quote.Tiers, wantTiers)
	}

	// The brackets must be the ones CalculateCost actually charges: a request
	// crossing the boundary pays bracket 0 for the first 100k input tokens,
	// bracket 1 for the remainder, and bracket 1's output rate for output.
	cost := model.CalculateCost(adapter.Usage{InputTokens: 150000, OutputTokens: 10}, 1)
	expected := 100000.0/1_000_000*quote.Tiers[0].InputPricePerM +
		50000.0/1_000_000*quote.Tiers[1].InputPricePerM +
		10.0/1_000_000*quote.Tiers[1].OutputPricePerM
	if math.Abs(cost.Credits-expected) > 1e-12 {
		t.Fatalf("CalculateCost = %v, bracket table implies %v", cost.Credits, expected)
	}
}

func TestPricingQuoteLegacyPreservesWeightsAndNeverZeroesNonZeroRates(t *testing.T) {
	model := Model{
		Weights: Weights{
			Request: 0.5, InputToken: 0.002, OutputToken: 0.006, ReasoningToken: 0.004,
		},
		Pricing: Pricing{PricingMode: PricingLegacy, PriceMultiplier: 0},
	}
	quote := quotePricing(model)
	if quote.Mode != PricingLegacy || quote.Legacy == nil || quote.PerMillion != nil || len(quote.Tiers) != 0 {
		t.Fatalf("quote = %+v, want a legacy quote", quote)
	}
	want := PricingQuoteLegacy{Request: 0.5, InputPer1k: 0.002, OutputPer1k: 0.006, ReasoningPer1k: 0.004}
	if *quote.Legacy != want {
		t.Fatalf("quote = %+v, want %+v", *quote.Legacy, want)
	}

	model.PriceMultiplier = 2.5
	quote = quotePricing(model)
	want = PricingQuoteLegacy{Request: 1.25, InputPer1k: 0.005, OutputPer1k: 0.015, ReasoningPer1k: 0.01}
	if *quote.Legacy != want {
		t.Fatalf("multiplied quote = %+v, want %+v", *quote.Legacy, want)
	}
}

func TestPricingQuotePreservesChatRequestPricesBeforeSettlement(t *testing.T) {
	chat := Model{Pricing: Pricing{
		PricingMode:     PricingPerMillion,
		RequestPrice:    0.0000004,
		PriceMultiplier: 1,
	}}
	quote := quotePricing(chat)
	if quote.PerMillion == nil || quote.PerMillion.RequestPrice != 0.0000004 {
		t.Fatalf("chat request price = %+v, want raw 4e-7", quote.PerMillion)
	}
	cost := chat.CalculateCost(adapter.Usage{InputTokens: 10}, 2)
	if cost.CostMicros != 1 {
		t.Fatalf("settled chat cost = %d micros, want 1", cost.CostMicros)
	}
	if math.Abs(cost.RequestFee-0.0000008) > 1e-15 {
		t.Fatalf("settled chat request fee = %v, want 8e-7", cost.RequestFee)
	}

	// A tiered hybrid row keeps the raw chat request rate in every bracket,
	// while its image base is the separately settled CalculateCost value.
	hybrid := Model{
		Capabilities: Capabilities{SupportsImageGen: true},
		Pricing: Pricing{
			PricingMode:     PricingPerMillion,
			RequestPrice:    0.0000004,
			PriceMultiplier: 1,
			PricingTierMode: TierModeFlat,
			PricingTiers: []PricingTier{
				{UpToTokens: 4096, InputPricePerM: 1, OutputPricePerM: 2, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 1},
				{UpToTokens: 0, InputPricePerM: 1, OutputPricePerM: 2, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 2},
			},
		},
	}
	hybridQuote := quotePricing(hybrid)
	if hybridQuote.PerMillion == nil || hybridQuote.PerMillion.RequestPrice != 0.0000004 {
		t.Fatalf("hybrid scalar chat request = %+v, want raw 4e-7", hybridQuote.PerMillion)
	}
	if len(hybridQuote.Tiers) != 2 || hybridQuote.Tiers[0].RequestPrice != 0.0000004 {
		t.Fatalf("hybrid tiers = %+v, want first chat request 4e-7", hybridQuote.Tiers)
	}
	if hybridQuote.Tiers[1].RequestPrice != 0.0000008 {
		t.Fatalf("hybrid second chat request = %v, want raw 8e-7", hybridQuote.Tiers[1].RequestPrice)
	}
	if hybridQuote.ImageRequestPrice == nil || *hybridQuote.ImageRequestPrice != 0 {
		t.Fatalf("hybrid image base = %v, want explicit 0", hybridQuote.ImageRequestPrice)
	}
}

func TestPricingQuoteImageBaseMatchesImageSettlement(t *testing.T) {
	cases := []struct {
		name          string
		model         Model
		group         float64
		wantMicros    int64
		wantChatPrice float64
	}{
		{
			name:          "per-million rounded at 1x then scaled",
			model:         Model{Capabilities: Capabilities{SupportsImageGen: true}, Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.005, PriceMultiplier: 0.3335}},
			group:         2,
			wantMicros:    3336,
			wantChatPrice: 0.005 * 0.3335,
		},
		{
			name:          "per-million image settles to free",
			model:         Model{Capabilities: Capabilities{SupportsImageGen: true}, Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.000001, PriceMultiplier: 0.4}},
			group:         2,
			wantMicros:    0,
			wantChatPrice: 0.000001 * 0.4,
		},
		{
			name:          "per-million image settles to two micros",
			model:         Model{Capabilities: Capabilities{SupportsImageGen: true}, Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.000001, PriceMultiplier: 0.6}},
			group:         2,
			wantMicros:    2,
			wantChatPrice: 0.000001 * 0.6,
		},
		{
			name:          "legacy keeps raw precision until one settlement rounding",
			model:         Model{Capabilities: Capabilities{SupportsImageGen: true}, Weights: Weights{Request: 0.005}, Pricing: Pricing{PricingMode: PricingLegacy, PriceMultiplier: 0.3335}},
			group:         2,
			wantMicros:    3335,
			wantChatPrice: 0.005 * 0.3335,
		},
		{
			name:          "legacy tiny image settles once",
			model:         Model{Capabilities: Capabilities{SupportsImageGen: true}, Weights: Weights{Request: 0.000001}, Pricing: Pricing{PricingMode: PricingLegacy, PriceMultiplier: 0.6}},
			group:         2,
			wantMicros:    1,
			wantChatPrice: 0.000001 * 0.6,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			quote := quotePricing(tc.model)
			if quote.ImageRequestPrice == nil {
				t.Fatalf("quote = %+v, want an image base", quote)
			}
			wantBase := tc.model.CalculateCost(adapter.Usage{}, 1).Credits
			if *quote.ImageRequestPrice != wantBase {
				t.Fatalf("image base = %v, want CalculateCost(empty, 1).Credits = %v", *quote.ImageRequestPrice, wantBase)
			}
			if got := UnitsToMicros(*quote.ImageRequestPrice * tc.group); got != tc.wantMicros {
				t.Fatalf("single-image settlement = %d micros, want %d", got, tc.wantMicros)
			}
			switch quote.Mode {
			case PricingPerMillion:
				if quote.PerMillion == nil || math.Abs(quote.PerMillion.RequestPrice-tc.wantChatPrice) > 1e-15 {
					t.Fatalf("chat request price = %+v, want raw %v", quote.PerMillion, tc.wantChatPrice)
				}
			case PricingLegacy:
				if quote.Legacy == nil || math.Abs(quote.Legacy.Request-tc.wantChatPrice) > 1e-15 {
					t.Fatalf("legacy chat request price = %+v, want raw %v", quote.Legacy, tc.wantChatPrice)
				}
			}
			if tc.wantMicros == 0 && tc.model.PricingMode == PricingPerMillion && tc.model.Pricing.RequestPrice == 0.000001 {
				payload, err := json.Marshal(quote)
				if err != nil {
					t.Fatalf("marshal quote: %v", err)
				}
				if !strings.Contains(string(payload), `"image_request_price":0`) {
					t.Fatalf("quote JSON = %s, want an explicit image_request_price 0", payload)
				}
			}
		})
	}
}

func TestPricingQuoteTieredImageBaseIsSeparateFromChatRequestPrices(t *testing.T) {
	model := Model{Capabilities: Capabilities{SupportsImageGen: true}, Pricing: Pricing{
		PricingMode:     PricingPerMillion,
		RequestPrice:    0.005,
		PriceMultiplier: 0.3335,
		PricingTierMode: TierModeFlat,
		PricingTiers: []PricingTier{
			{UpToTokens: 4096, InputPricePerM: 1, OutputPricePerM: 2, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 1},
			{UpToTokens: 0, InputPricePerM: 2, OutputPricePerM: 4, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 1.5},
		},
	}}
	quote := quotePricing(model)
	if len(quote.Tiers) != 2 {
		t.Fatalf("tiers = %+v, want 2 brackets", quote.Tiers)
	}
	if quote.ImageRequestPrice == nil {
		t.Fatalf("quote = %+v, want an image base", quote)
	}
	wantBase := model.CalculateCost(adapter.Usage{}, 1).Credits
	if *quote.ImageRequestPrice != wantBase {
		t.Fatalf("image base = %v, want CalculateCost(empty, 1).Credits = %v", *quote.ImageRequestPrice, wantBase)
	}
	if got := UnitsToMicros(*quote.ImageRequestPrice * 2); got != 3336 {
		t.Fatalf("single-image settlement = %d micros, want 3336", got)
	}
	if want := 0.005 * 0.3335; math.Abs(quote.Tiers[0].RequestPrice-want) > 1e-15 {
		t.Fatalf("first bracket chat request = %v, want raw %v", quote.Tiers[0].RequestPrice, want)
	}
	if quote.PerMillion == nil || quote.PerMillion.RequestPrice != quote.Tiers[0].RequestPrice {
		t.Fatalf("scalar chat request = %+v, want the raw first bracket rate", quote.PerMillion)
	}
	if want := 0.005 * 0.3335 * 1.5; math.Abs(quote.Tiers[1].RequestPrice-want) > 1e-12 {
		t.Fatalf("second bracket chat request = %v, want raw %v", quote.Tiers[1].RequestPrice, want)
	}
}

func TestSquareModelImageBaseFollowsEffectiveImageEndpoints(t *testing.T) {
	base := Model{
		ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", ModelID: "vendor/image-chat", DisplayName: "Image Chat", Usable: true,
		ProviderKind: adapter.KindOpenAI,
		Capabilities: Capabilities{SupportsImageGen: true},
		Pricing:      Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.005, PriceMultiplier: 0.3335},
	}
	withImage := toSquareModel(base, 1, adapter.KindOpenAI, []string{"Default"})
	if withImage.Pricing.ImageRequestPrice == nil || *withImage.Pricing.ImageRequestPrice != base.CalculateCost(adapter.Usage{}, 1).Credits {
		t.Fatalf("image quote = %+v, want CalculateCost(empty, 1).Credits", withImage.Pricing)
	}
	if withImage.Pricing.PerMillion == nil || math.Abs(withImage.Pricing.PerMillion.RequestPrice-0.005*0.3335) > 1e-15 {
		t.Fatalf("chat quote = %+v, want the raw chat request price", withImage.Pricing.PerMillion)
	}

	// Anthropic refuses image generation, so the effective endpoints carry no
	// image price even though the row is marked image-capable.
	withoutImage := toSquareModel(base, 1, adapter.KindAnthropic, []string{"Default"})
	if withoutImage.Pricing.ImageRequestPrice != nil {
		t.Fatalf("anthropic image quote = %v, want omitted", *withoutImage.Pricing.ImageRequestPrice)
	}
	payload, err := json.Marshal(withoutImage.Pricing)
	if err != nil {
		t.Fatalf("marshal quote: %v", err)
	}
	if strings.Contains(string(payload), "image_request_price") {
		t.Fatalf("quote JSON = %s, want image_request_price omitted", payload)
	}

	chatOnly := base
	chatOnly.Capabilities.SupportsImageGen = false
	plain := toSquareModel(chatOnly, 1, adapter.KindOpenAI, nil)
	if plain.Pricing.ImageRequestPrice != nil {
		t.Fatalf("chat-only image quote = %v, want omitted", *plain.Pricing.ImageRequestPrice)
	}

	free := Model{
		Capabilities: Capabilities{SupportsImageGen: true},
		Pricing:      Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.0000004, PriceMultiplier: 1},
	}
	freeEntry := toSquareModel(free, 1, adapter.KindOpenAI, nil)
	if freeEntry.Pricing.ImageRequestPrice == nil || *freeEntry.Pricing.ImageRequestPrice != 0 {
		t.Fatalf("free image quote = %+v, want explicit 0", freeEntry.Pricing.ImageRequestPrice)
	}
	if freeEntry.Pricing.PerMillion == nil || freeEntry.Pricing.PerMillion.RequestPrice != 0.0000004 {
		t.Fatalf("free model chat quote = %+v, want raw 4e-7", freeEntry.Pricing.PerMillion)
	}
}

func TestEffectiveGroupMultiplierMirrorsBilling(t *testing.T) {
	for _, tc := range []struct {
		in   float64
		want float64
	}{
		{0, 1}, {-0.5, 1}, {math.NaN(), 1}, {math.Inf(1), 1},
		{0.25, 0.25}, {1, 1}, {2.5, 2.5},
	} {
		if got := effectiveGroupMultiplier(tc.in); got != tc.want {
			t.Errorf("effectiveGroupMultiplier(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestSquareModelPublicIdentityAndViewOnlyCopyableRef(t *testing.T) {
	const rowID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	// An unaliased model's public identity falls back to its upstream model
	// id, matching /api/models and /v1/models; operators set api_name to keep
	// the upstream id private.
	unaliased := toSquareModel(Model{
		ID: rowID, ModelID: "vendor/upstream-model", DisplayName: "Friendly", Usable: true,
		ProviderKind: adapter.KindOpenAI,
	}, 1, adapter.KindOpenAI, []string{"Default"})
	if !reflect.DeepEqual(unaliased.GroupNames, []string{"Default"}) {
		t.Fatalf("unaliased group_names = %v, want [Default]", unaliased.GroupNames)
	}
	if unaliased.APIName != "vendor/upstream-model" {
		t.Fatalf("unaliased api_name = %q, want the model id fallback", unaliased.APIName)
	}
	aliased := toSquareModel(Model{
		ID: rowID, ModelID: "vendor/upstream-model", APIName: "public-alias", DisplayName: "Friendly", Usable: true,
		ProviderKind: adapter.KindOpenAI,
	}, 1, adapter.KindOpenAI, nil)
	if aliased.APIName != "public-alias" {
		t.Fatalf("aliased api_name = %q, want public-alias", aliased.APIName)
	}
	// A view-only row keeps its display details and pricing, but gets no
	// copyable API ref that could collide with or resolve to a usable row.
	viewOnly := toSquareModel(Model{
		ID: rowID, ModelID: "vendor/upstream-model", DisplayName: "View Only",
		Description: "Visible without use permission", Usable: false,
		Pricing: Pricing{PricingMode: PricingLegacy},
	}, 1, adapter.KindOpenAI, []string{"Default", "Slow"})
	if !reflect.DeepEqual(viewOnly.GroupNames, []string{"Default", "Slow"}) {
		t.Fatalf("view-only group_names = %v, want [Default Slow]", viewOnly.GroupNames)
	}
	if viewOnly.APIName != "" {
		t.Fatalf("view-only api_name = %q, want empty", viewOnly.APIName)
	}
	if viewOnly.DisplayName != "View Only" || viewOnly.Description != "Visible without use permission" || viewOnly.Usable {
		t.Fatalf("view-only row lost its display fields: %+v", viewOnly)
	}
}

func TestSquareEndpointsFollowCapabilitiesAndEffectiveProviderKind(t *testing.T) {
	wantChat := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}
	wantImage := append(append([]string{}, wantChat...), "/v1/images/generations", "/v1/images/edits")

	chat := squareEndpoints(Model{}, "")
	if !reflect.DeepEqual(chat, wantChat) {
		t.Fatalf("chat endpoints = %v, want %v", chat, wantChat)
	}
	// Non-routed rows use their own provider's kind.
	if got := squareEndpoints(Model{
		ProviderKind: adapter.KindOpenAI, Capabilities: Capabilities{SupportsImageGen: true},
	}, adapter.KindOpenAI); !reflect.DeepEqual(got, wantImage) {
		t.Fatalf("openai image endpoints = %v, want %v", got, wantImage)
	}
	// The Anthropic adapter refuses image generation, so an image-capable row
	// behind it must not advertise endpoints that can only fail.
	if got := squareEndpoints(Model{
		ProviderKind: adapter.KindAnthropic, Capabilities: Capabilities{SupportsImageGen: true},
	}, adapter.KindAnthropic); !reflect.DeepEqual(got, wantChat) {
		t.Fatalf("anthropic image endpoints = %v, want only chat endpoints %v", got, wantChat)
	}
}

func TestSquareAudioEndpointsFollowOptionalCapabilitiesAndOpenAIProvider(t *testing.T) {
	tts := simulatedAudioCapabilities{speech: true}
	asr := simulatedAudioCapabilities{transcription: true}
	both := simulatedAudioCapabilities{speech: true, transcription: true}
	none := simulatedAudioCapabilities{}
	wantChat := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}

	plain := Model{ProviderKind: adapter.KindOpenAI}
	if got := squareEndpointsFor(plain, adapter.KindOpenAI, tts); !reflect.DeepEqual(got, []string{"/v1/audio/speech"}) {
		t.Fatalf("tts endpoints = %v, want speech only", got)
	}
	if got := squareEndpointsFor(plain, adapter.KindOpenAI, asr); !reflect.DeepEqual(got, []string{"/v1/audio/transcriptions"}) {
		t.Fatalf("asr endpoints = %v, want transcriptions only", got)
	}
	if got := squareEndpointsFor(plain, adapter.KindOpenAI, both); !reflect.DeepEqual(got, []string{"/v1/audio/speech", "/v1/audio/transcriptions"}) {
		t.Fatalf("both audio endpoints = %v, want speech and transcriptions", got)
	}
	// Without the optional interface (or with both flags false) the ordinary
	// chat endpoints stay untouched.
	if got := squareEndpointsFor(plain, adapter.KindOpenAI, none); !reflect.DeepEqual(got, wantChat) {
		t.Fatalf("no-audio endpoints = %v, want %v", got, wantChat)
	}
	if got := squareEndpointsFor(plain, adapter.KindOpenAI, nil); !reflect.DeepEqual(got, wantChat) {
		t.Fatalf("nil-audio endpoints = %v, want %v", got, wantChat)
	}

	// Audio-marked rows leave the chat picker, so the square must not
	// advertise chat endpoints for them; a valid image endpoint stays.
	withImage := Model{ProviderKind: adapter.KindOpenAI, Capabilities: Capabilities{SupportsImageGen: true}}
	wantHybrid := []string{"/v1/audio/speech", "/v1/images/generations", "/v1/images/edits"}
	if got := squareEndpointsFor(withImage, adapter.KindOpenAI, tts); !reflect.DeepEqual(got, wantHybrid) {
		t.Fatalf("audio image endpoints = %v, want %v", got, wantHybrid)
	}
	// Audio is served by the OpenAI adapter only: a valid non-OpenAI route
	// lists neither audio nor chat endpoints for an audio-marked row.
	if got := squareEndpointsFor(plain, adapter.KindAnthropic, both); got == nil || len(got) != 0 {
		t.Fatalf("anthropic audio endpoints = %#v, want an empty slice", got)
	}
	// A route target that is missing or disabled stays uncallable even when
	// the row carries audio capabilities.
	broken := Model{ProviderKind: adapter.KindOpenAI, RouteToID: "missing"}
	if got := squareEndpointsFor(broken, "", both); got == nil || len(got) != 0 {
		t.Fatalf("broken route audio endpoints = %#v, want an empty slice", got)
	}
	// A route to an OpenAI target is effective for audio endpoints.
	routed := Model{ProviderKind: adapter.KindAnthropic, RouteToID: "target"}
	if got := squareEndpointsFor(routed, adapter.KindOpenAI, asr); !reflect.DeepEqual(got, []string{"/v1/audio/transcriptions"}) {
		t.Fatalf("routed audio endpoints = %v, want transcriptions only", got)
	}
}

func TestSquareAudioRequestPriceUsesEmptyUsageFirstTierSettlement(t *testing.T) {
	tts := simulatedAudioCapabilities{speech: true}
	tiered := Model{ProviderKind: adapter.KindOpenAI, Pricing: Pricing{
		PricingMode: PricingPerMillion, RequestPrice: 0.005, PriceMultiplier: 0.3335,
		PricingTierMode: TierModeFlat,
		PricingTiers: []PricingTier{
			{UpToTokens: 4096, InputPricePerM: 1, OutputPricePerM: 2, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 2},
			{UpToTokens: 0, InputPricePerM: 2, OutputPricePerM: 4, ThinkingPricePerM: -1, CacheReadPricePerM: -1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1, Multiplier: 4},
		},
	}}
	cases := []struct {
		name       string
		model      Model
		caps       simulatedAudioCapabilities
		group      float64
		wantMicros int64
	}{
		{
			name:       "per-million rounded at 1x then scaled",
			model:      Model{ProviderKind: adapter.KindOpenAI, Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.005, PriceMultiplier: 0.3335}},
			caps:       tts,
			group:      2,
			wantMicros: 3336,
		},
		{
			name:       "per-million settles to free",
			model:      Model{ProviderKind: adapter.KindOpenAI, Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.000001, PriceMultiplier: 0.4}},
			caps:       tts,
			group:      2,
			wantMicros: 0,
		},
		{
			name:       "per-million settles to two micros",
			model:      Model{ProviderKind: adapter.KindOpenAI, Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.000001, PriceMultiplier: 0.6}},
			caps:       tts,
			group:      2,
			wantMicros: 2,
		},
		{
			name:       "legacy keeps raw precision until one settlement rounding",
			model:      Model{ProviderKind: adapter.KindOpenAI, Weights: Weights{Request: 0.005}, Pricing: Pricing{PricingMode: PricingLegacy, PriceMultiplier: 0.3335}},
			caps:       tts,
			group:      2,
			wantMicros: 3335,
		},
		{
			name:       "legacy tiny settles once",
			model:      Model{ProviderKind: adapter.KindOpenAI, Weights: Weights{Request: 0.000001}, Pricing: Pricing{PricingMode: PricingLegacy, PriceMultiplier: 0.6}},
			caps:       tts,
			group:      2,
			wantMicros: 1,
		},
		{
			name:       "explicit free audio",
			model:      Model{ProviderKind: adapter.KindOpenAI, Pricing: Pricing{PricingMode: PricingPerMillion}},
			caps:       tts,
			group:      2,
			wantMicros: 0,
		},
		{
			name:       "empty usage takes the first tier multiplier",
			model:      tiered,
			caps:       tts,
			group:      2,
			wantMicros: 6670,
		},
		{
			name:       "transcription only uses the same base",
			model:      Model{ProviderKind: adapter.KindOpenAI, Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.005, PriceMultiplier: 0.3335}},
			caps:       simulatedAudioCapabilities{transcription: true},
			group:      2,
			wantMicros: 3336,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			quote := quotePricingFor(tc.model, tc.caps)
			if quote.AudioRequestPrice == nil {
				t.Fatalf("quote = %+v, want an audio request base", quote)
			}
			wantBase := tc.model.CalculateCost(adapter.Usage{}, 1).Credits
			if *quote.AudioRequestPrice != wantBase {
				t.Fatalf("audio base = %v, want CalculateCost(empty, 1).Credits = %v", *quote.AudioRequestPrice, wantBase)
			}
			if got := UnitsToMicros(*quote.AudioRequestPrice * tc.group); got != tc.wantMicros {
				t.Fatalf("audio settlement = %d micros, want %d", got, tc.wantMicros)
			}
		})
	}

	// Ordinary chat and image quotes keep no audio base.
	chatQuote := quotePricingFor(Model{Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.5}}, simulatedAudioCapabilities{})
	if chatQuote.AudioRequestPrice != nil {
		t.Fatalf("non-audio quote = %+v, want no audio base", chatQuote)
	}
	if nilQuote := quotePricingFor(Model{Pricing: Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.5}}, nil); nilQuote.AudioRequestPrice != nil {
		t.Fatalf("nil-capability quote = %+v, want no audio base", nilQuote)
	}
}

func TestSquareModelAudioQuoteFollowsEffectiveAudioEndpoints(t *testing.T) {
	base := Model{
		ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", ModelID: "vendor/voice", DisplayName: "Voice", Usable: true,
		ProviderKind: adapter.KindOpenAI,
		Pricing:      Pricing{PricingMode: PricingPerMillion, RequestPrice: 0.005, PriceMultiplier: 0.3335},
	}
	tts := simulatedAudioCapabilities{speech: true}
	withAudio := toSquareModelFor(base, 1, adapter.KindOpenAI, []string{"Default"}, tts)
	if !reflect.DeepEqual(withAudio.Endpoints, []string{"/v1/audio/speech"}) {
		t.Fatalf("audio endpoints = %v, want speech only", withAudio.Endpoints)
	}
	wantBase := base.CalculateCost(adapter.Usage{}, 1).Credits
	if withAudio.Pricing.AudioRequestPrice == nil || *withAudio.Pricing.AudioRequestPrice != wantBase {
		t.Fatalf("audio quote = %+v, want CalculateCost(empty, 1).Credits = %v", withAudio.Pricing, wantBase)
	}
	// The raw chat quote and image semantics are left alone.
	if withAudio.Pricing.PerMillion == nil || math.Abs(withAudio.Pricing.PerMillion.RequestPrice-0.005*0.3335) > 1e-15 {
		t.Fatalf("chat quote = %+v, want raw chat request price", withAudio.Pricing.PerMillion)
	}
	if withAudio.Pricing.ImageRequestPrice != nil {
		t.Fatalf("plain audio image quote = %v, want omitted", *withAudio.Pricing.ImageRequestPrice)
	}

	// Same audio-marked row behind Anthropic: no audio endpoints, no audio
	// quote, no chat endpoints, and no image endpoints either.
	withoutAudio := toSquareModelFor(base, 1, adapter.KindAnthropic, []string{"Default"}, tts)
	if len(withoutAudio.Endpoints) != 0 {
		t.Fatalf("anthropic audio endpoints = %v, want none", withoutAudio.Endpoints)
	}
	if withoutAudio.Pricing.AudioRequestPrice != nil {
		t.Fatalf("anthropic audio quote = %v, want omitted", *withoutAudio.Pricing.AudioRequestPrice)
	}
	payload, err := json.Marshal(withoutAudio.Pricing)
	if err != nil {
		t.Fatalf("marshal quote: %v", err)
	}
	if strings.Contains(string(payload), "audio_request_price") {
		t.Fatalf("quote JSON = %s, want audio_request_price omitted", payload)
	}

	// Audio and image capabilities on one OpenAI row keep both endpoints and
	// both per-request bases, still without chat endpoints.
	hybrid := base
	hybrid.Capabilities.SupportsImageGen = true
	hybridEntry := toSquareModelFor(hybrid, 1, adapter.KindOpenAI, nil, tts)
	wantHybrid := []string{"/v1/audio/speech", "/v1/images/generations", "/v1/images/edits"}
	if !reflect.DeepEqual(hybridEntry.Endpoints, wantHybrid) {
		t.Fatalf("hybrid endpoints = %v, want %v", hybridEntry.Endpoints, wantHybrid)
	}
	if hybridEntry.Pricing.ImageRequestPrice == nil || *hybridEntry.Pricing.ImageRequestPrice != wantBase {
		t.Fatalf("hybrid image quote = %+v, want %v", hybridEntry.Pricing.ImageRequestPrice, wantBase)
	}
	if hybridEntry.Pricing.AudioRequestPrice == nil || *hybridEntry.Pricing.AudioRequestPrice != wantBase {
		t.Fatalf("hybrid audio quote = %+v, want %v", hybridEntry.Pricing.AudioRequestPrice, wantBase)
	}

	// An explicit free audio price stays present in the response as 0.
	free := base
	free.Pricing.RequestPrice = 0
	freeEntry := toSquareModelFor(free, 1, adapter.KindOpenAI, nil, tts)
	if freeEntry.Pricing.AudioRequestPrice == nil || *freeEntry.Pricing.AudioRequestPrice != 0 {
		t.Fatalf("free audio quote = %+v, want explicit 0", freeEntry.Pricing.AudioRequestPrice)
	}
	payload, err = json.Marshal(freeEntry.Pricing)
	if err != nil {
		t.Fatalf("marshal free quote: %v", err)
	}
	if !strings.Contains(string(payload), `"audio_request_price":0`) {
		t.Fatalf("free quote JSON = %s, want explicit audio_request_price 0", payload)
	}
}

func TestEffectiveProviderKindFollowsRouteTarget(t *testing.T) {
	const targetID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	targetKinds := map[string]adapter.Kind{
		targetID: adapter.KindAnthropic,
	}

	// A non-routed row keeps its own provider kind; a routed row uses the
	// target's provider kind because Authorize sends the call there.
	if got := effectiveProviderKind(Model{ProviderKind: adapter.KindOpenAI}, nil); got != adapter.KindOpenAI {
		t.Fatalf("non-routed kind = %q, want openai", got)
	}
	if got := effectiveProviderKind(Model{ProviderKind: adapter.KindOpenAI, RouteToID: targetID}, targetKinds); got != adapter.KindAnthropic {
		t.Fatalf("routed kind = %q, want anthropic target kind", got)
	}

	// A route whose target is missing or disabled has no callable provider:
	// Authorize refuses it, so it must not fall back to the listed row's own
	// kind and advertise endpoints that cannot answer.
	missingRoute := Model{ProviderKind: adapter.KindOpenAI, RouteToID: "missing"}
	if got := effectiveProviderKind(missingRoute, targetKinds); got != "" {
		t.Fatalf("missing target kind = %q, want no effective kind", got)
	}
	if got := squareEndpoints(missingRoute, ""); got == nil || len(got) != 0 {
		t.Fatalf("missing target endpoints = %#v, want an empty slice", got)
	}
	unnamedTargetRoute := Model{ProviderKind: adapter.KindAnthropic, RouteToID: targetID}
	if got := effectiveProviderKind(unnamedTargetRoute, nil); got != "" {
		t.Fatalf("nil target kind map = %q, want no effective kind", got)
	}
	if got := squareEndpoints(unnamedTargetRoute, ""); got == nil || len(got) != 0 {
		t.Fatalf("disabled target endpoints = %#v, want an empty slice", got)
	}

	// (1) OpenAI route row -> Anthropic target: no image endpoints.
	openAIRoute := Model{
		ProviderKind: adapter.KindOpenAI, RouteToID: targetID,
		Capabilities: Capabilities{SupportsImageGen: true},
	}
	kind := effectiveProviderKind(openAIRoute, targetKinds)
	if got := squareEndpoints(openAIRoute, kind); !reflect.DeepEqual(got, []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}) {
		t.Fatalf("openai route to anthropic endpoints = %v, want chat only", got)
	}

	// (2) Anthropic route row -> OpenAI target: image endpoints advertised.
	openAITargets := map[string]adapter.Kind{targetID: adapter.KindOpenAI}
	anthropicRoute := Model{
		ProviderKind: adapter.KindAnthropic, RouteToID: targetID,
		Capabilities: Capabilities{SupportsImageGen: true},
	}
	kind = effectiveProviderKind(anthropicRoute, openAITargets)
	wantImage := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses", "/v1/images/generations", "/v1/images/edits"}
	if got := squareEndpoints(anthropicRoute, kind); !reflect.DeepEqual(got, wantImage) {
		t.Fatalf("anthropic route to openai endpoints = %v, want %v", got, wantImage)
	}

	// (4) The capability is the listed row's: supports_image_gen=false stays
	// chat-only even when the target is an OpenAI image model.
	noImageRoute := Model{ProviderKind: adapter.KindAnthropic, RouteToID: targetID}
	kind = effectiveProviderKind(noImageRoute, openAITargets)
	if got := squareEndpoints(noImageRoute, kind); !reflect.DeepEqual(got, []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}) {
		t.Fatalf("route row without image capability endpoints = %v, want chat only", got)
	}
}

func TestRouteProviderKindsLooksUpUniqueTargetsInOneQuery(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	createProvider := func(name string, kind adapter.Kind, enabled bool) provider.Provider {
		t.Helper()
		record, err := f.providers.Create(ctx, provider.CreateInput{
			Name: name, Kind: kind, BaseURL: "https://" + name + ".example/v1", APIKey: "sk-test-key-1234", Enabled: enabled,
		}, true)
		if err != nil {
			t.Fatalf("create provider %s: %v", name, err)
		}
		return record
	}
	openAI := createProvider("openai", adapter.KindOpenAI, true)
	anthropic := createProvider("anthropic", adapter.KindAnthropic, true)
	disabled := createProvider("disabled", adapter.KindOpenAI, false)

	openTarget := f.model(t, openAI.ID, "openai-target")
	anthropicTarget := f.model(t, anthropic.ID, "anthropic-target")
	disabledTarget := f.model(t, disabled.ID, "disabled-target")
	disabledModelTarget := f.model(t, openAI.ID, "disabled-model-target")
	disabledModel := false
	if _, err := f.models.Update(ctx, disabledModelTarget.ID, Update{Enabled: &disabledModel}); err != nil {
		t.Fatalf("disable target model: %v", err)
	}

	kinds, err := f.models.RouteProviderKinds(ctx, []string{
		openTarget.ID, anthropicTarget.ID, disabledTarget.ID, disabledModelTarget.ID, openTarget.ID,
		"01ARZ3NDEKTSV4RRFFQ69G5FAV",
	})
	if err != nil {
		t.Fatalf("RouteProviderKinds: %v", err)
	}
	want := map[string]adapter.Kind{
		openTarget.ID:      adapter.KindOpenAI,
		anthropicTarget.ID: adapter.KindAnthropic,
	}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("route provider kinds = %+v, want %+v (disabled provider, disabled model and missing ids absent)", kinds, want)
	}
	empty, err := f.models.RouteProviderKinds(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty lookup = %+v / %v, want an empty map and no error", empty, err)
	}
}
func TestSquareGroupNamesPerModelFollowPublishedGroups(t *testing.T) {
	groups := []group.Group{
		{ID: "g1", Name: "Default", AllowAllModels: true, SortOrder: 0},
		{ID: "g2", Name: "Viewers", AllowAllModels: false, SortOrder: 1},
		{ID: "g3", Name: "Slow", AllowAllModels: false, SortOrder: 2},
		{ID: "g4", Name: "Unrelated", AllowAllModels: false, SortOrder: 3},
		{ID: "g5", Name: "Staff", AllowAllModels: false, SortOrder: 4},
	}
	records := []Model{
		{ID: "m-public", DisplayName: "Public A", Usable: true},
		{ID: "m-view", DisplayName: "View T", Usable: false},
		{ID: "m-img", DisplayName: "Image", Usable: true},
		{ID: "m-none", DisplayName: "Unreachable", Usable: false},
	}
	grants := map[string][]string{
		"m-public": {"g2", "g3"}, // Viewers(view) + Slow(use)
		"m-view":   {"g3"},       // Slow has a view-only grant
		"m-img":    {},           // only the allow_all Default group reaches it
	}
	published := map[string]bool{"Default": true, "Viewers": true, "Slow": true, "Staff": true}

	names := squareGroupNames(records, groups, grants, published, "")
	want := map[string][]string{
		"m-public": {"Default", "Viewers", "Slow"},
		"m-view":   {"Default", "Slow"},
		"m-img":    {"Default"},
		// The allow_all group reaches every listed row; the unpublished
		// Unrelated group never appears on any model.
		"m-none": {"Default"},
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("group names = %+v, want %+v (unpublished Unrelated omitted)", names, want)
	}

	// A signed-in administrator reaches every listed row even when their own
	// group has no grant; its name is appended once to every model.
	adminNames := squareGroupNames(records, groups, grants, published, "Staff")
	adminWant := map[string][]string{
		"m-public": {"Default", "Viewers", "Slow", "Staff"},
		"m-view":   {"Default", "Slow", "Staff"},
		"m-img":    {"Default", "Staff"},
		"m-none":   {"Default", "Staff"},
	}
	if !reflect.DeepEqual(adminNames, adminWant) {
		t.Fatalf("admin group names = %+v, want %+v", adminNames, adminWant)
	}
	// An admin whose group already reaches the model through a grant or
	// allow_all_models does not get a duplicate entry.
	already := squareGroupNames(records, groups, grants, published, "Slow")
	for _, name := range already["m-public"] {
		count := 0
		for _, candidate := range already["m-public"] {
			if candidate == name {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("admin appended duplicate %q in %v", name, already["m-public"])
		}
	}
	if got := already["m-img"]; !reflect.DeepEqual(got, []string{"Default", "Slow"}) {
		t.Fatalf("admin Slow group on m-img = %v, want [Default Slow]", got)
	}
}

func TestModelGroupIDsLooksUpListedModelsInOneQuery(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	providerRecord := f.provider(t, "Example")
	first := f.model(t, providerRecord.ID, "first")
	second := f.model(t, providerRecord.ID, "second")
	third := f.model(t, providerRecord.ID, "third")
	viewers, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "Viewers"})
	if err != nil {
		t.Fatal(err)
	}
	slow, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "Slow"})
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "Unrelated"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.models.SetGroupModels(ctx, nil, viewers.ID, []GroupGrant{
		{ModelID: first.ID, Access: AccessView},
		{ModelID: second.ID, Access: AccessUse},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.models.SetGroupModels(ctx, nil, slow.ID, []GroupGrant{
		{ModelID: first.ID, Access: AccessUse},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.models.SetGroupModels(ctx, nil, unrelated.ID, []GroupGrant{
		{ModelID: third.ID, Access: AccessUse},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := f.models.ModelGroupIDs(ctx, []string{first.ID, second.ID, first.ID, "01ARZ3NDEKTSV4RRFFQ69G5FAV"})
	if err != nil {
		t.Fatalf("ModelGroupIDs: %v", err)
	}
	sortStrings := func(values []string) []string {
		out := append([]string(nil), values...)
		for i := 0; i < len(out); i++ {
			for j := i + 1; j < len(out); j++ {
				if out[j] < out[i] {
					out[i], out[j] = out[j], out[i]
				}
			}
		}
		return out
	}
	for modelID, values := range got {
		got[modelID] = sortStrings(values)
	}
	wantFirst := sortStrings([]string{viewers.ID, slow.ID})
	if !reflect.DeepEqual(got[first.ID], wantFirst) {
		t.Fatalf("first grants = %v, want %v", got[first.ID], wantFirst)
	}
	if !reflect.DeepEqual(got[second.ID], []string{viewers.ID}) {
		t.Fatalf("second grants = %v, want [viewers]", got[second.ID])
	}
	if _, ok := got[third.ID]; ok {
		t.Fatalf("third was not listed but appeared in %+v", got)
	}
	if _, ok := got["01ARZ3NDEKTSV4RRFFQ69G5FAV"]; ok {
		t.Fatalf("missing model appeared in %+v", got)
	}
	empty, err := f.models.ModelGroupIDs(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty lookup = %+v / %v, want an empty map and no error", empty, err)
	}
}
