package model

import (
	"math"
	"reflect"
	"testing"
)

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
	if quote.Tiered {
		t.Fatal("non-tiered model reported as tiered")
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
	// The first bracket is what a small request pays: its input and output
	// replace the base rates, its own multiplier and the model's multiplier
	// apply, while explicit model rates for thinking and caches win over the
	// tier's inherit markers, exactly as CalculateCost settles them.
	want := PricingQuotePerMillion{
		InputPerM: 5, OutputPerM: 8, ThinkingPerM: 30,
		CacheReadPerM: 1, CacheWritePerM: 2, CacheWrite1hPerM: 3,
		RequestPrice: 0,
	}
	if *quote.PerMillion != want {
		t.Fatalf("quote = %+v, want %+v", *quote.PerMillion, want)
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
	if quote.Mode != PricingLegacy || quote.Legacy == nil || quote.PerMillion != nil {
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

func TestSquareEndpointsFollowCapabilities(t *testing.T) {
	chat := squareEndpoints(Model{})
	wantChat := []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"}
	if !reflect.DeepEqual(chat, wantChat) {
		t.Fatalf("chat endpoints = %v, want %v", chat, wantChat)
	}
	image := squareEndpoints(Model{Capabilities: Capabilities{SupportsImageGen: true}})
	wantImage := append(append([]string{}, wantChat...), "/v1/images/generations", "/v1/images/edits")
	if !reflect.DeepEqual(image, wantImage) {
		t.Fatalf("image endpoints = %v, want %v", image, wantImage)
	}
}
