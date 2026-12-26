package model

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestLegacyPricingRemainsLossless(t *testing.T) {
	m := Model{
		Weights: Weights{
			Request:        0.5,
			InputToken:     1.0,
			OutputToken:    3.0,
			ReasoningToken: 2.0,
		},
	}
	u := adapter.Usage{
		InputTokens:     2000,
		OutputTokens:    500,
		ReasoningTokens: 1000,
		CacheReadTokens: 1500,
	}
	// Legacy ignores cache discounts and charges 0.5 + 2*1 + 0.5*3 + 1*2 = 6.0.
	got := m.CalculateCost(u, 1)
	if !near(got.Credits, 6.0) || got.CostMicros != 6_000_000 {
		t.Fatalf("legacy cost = %+v, want 6.0", got)
	}
	if !near(m.Credits(u), 6.0) {
		t.Fatalf("Credits = %v, want 6.0", m.Credits(u))
	}
	// With group multiplier 1.5x, legacy scales cleanly too.
	scaled := m.CalculateCost(u, 1.5)
	if !near(scaled.Credits, 9.0) || scaled.CostMicros != 9_000_000 {
		t.Fatalf("scaled legacy cost = %+v, want 9.0", scaled)
	}
}

func TestPerMillionPricingCacheThinkingAndMultipliers(t *testing.T) {
	m := Model{
		Pricing: Pricing{
			PricingMode:           PricingPerMillion,
			InputPricePerM:        3.0,
			OutputPricePerM:       15.0,
			ThinkingPricePerM:     10.0,
			CacheReadPricePerM:    0.3,
			CacheWritePricePerM:   3.75,
			CacheWrite1hPricePerM: 6.0,
			RequestPrice:          0.01,
			PriceMultiplier:       1.2,
			PricingTierMode:       TierModeFlat,
		},
	}
	// Total input = 1,000,000: 200k uncached, 500k cache read, 200k 5m write, 100k 1h write
	// Output = 100k, Thinking = 200k
	u := adapter.Usage{
		InputTokens:           1_000_000,
		CacheReadTokens:       500_000,
		CacheCreationTokens:   300_000,
		CacheCreation5mTokens: 200_000,
		CacheCreation1hTokens: 100_000,
		OutputTokens:          100_000,
		ReasoningTokens:       200_000,
	}
	// Base before multiplier:
	//   uncached: 0.2 * 3.0 = 0.60
	//   cacheRead: 0.5 * 0.30 = 0.15
	//   write5m: 0.2 * 3.75 = 0.75
	//   write1h: 0.1 * 6.00 = 0.60
	//   output: 0.1 * 15.0 = 1.50
	//   thinking: 0.2 * 10.0 = 2.00
	//   request: 0.01
	//   subtotal = 5.61
	// Multiplier: 1.2 (model) * 0.5 (VIP group) = 0.6 -> 5.61 * 0.6 = 3.366
	got := m.CalculateCost(u, 0.5)
	if !near(got.Credits, 3.366) || got.CostMicros != 3_366_000 {
		t.Fatalf("per-million cost = %+v, want 3.366 (3366000 micros)", got)
	}
}

func TestPerMillionPricingInheritanceAndFreeThinking(t *testing.T) {
	// -1 inherits parent rate; 0 explicitly sets free.
	m := Model{
		Pricing: Pricing{
			PricingMode:           PricingPerMillion,
			InputPricePerM:        2.0,
			OutputPricePerM:       8.0,
			ThinkingPricePerM:     -1, // inherits output (8.0)
			CacheReadPricePerM:    -1, // inherits input (2.0)
			CacheWritePricePerM:   2.5,
			CacheWrite1hPricePerM: -1, // inherits cache write 5m (2.5)
			PriceMultiplier:       1.0,
		},
	}
	u := adapter.Usage{
		InputTokens:           1_000_000,
		CacheReadTokens:       500_000,
		CacheCreationTokens:   500_000,
		CacheCreation1hTokens: 500_000,
		OutputTokens:          500_000,
		ReasoningTokens:       500_000,
	}
	// cacheRead: 0.5*2 = 1.0, write1h: 0.5*2.5 = 1.25, output: 0.5*8 = 4.0, thinking: 0.5*8 = 4.0 -> 10.25
	got := m.CalculateCost(u, 1)
	if !near(got.Credits, 10.25) {
		t.Fatalf("inherited cost = %+v, want 10.25", got)
	}

	m.ThinkingPricePerM = 0
	gotFreeThink := m.CalculateCost(u, 1)
	if !near(gotFreeThink.Credits, 6.25) {
		t.Fatalf("free thinking cost = %+v, want 6.25", gotFreeThink)
	}
}

func TestFlatContextTiers(t *testing.T) {
	m := Model{
		Pricing: Pricing{
			PricingMode:     PricingPerMillion,
			InputPricePerM:  2.0,
			OutputPricePerM: 10.0,
			PriceMultiplier: 1.0,
			PricingTierMode: TierModeFlat,
			PricingTiers: []PricingTier{
				{UpToTokens: 200_000, InputPricePerM: 2.0, OutputPricePerM: 10.0, ThinkingPricePerM: -1, CacheReadPricePerM: 0.2, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
				{UpToTokens: 0, InputPricePerM: 4.0, OutputPricePerM: 20.0, ThinkingPricePerM: -1, CacheReadPricePerM: 0.4, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
			},
		},
	}
	// 100k input + 10k output -> tier 0: 0.1*2 + 0.01*10 = 0.30
	small := m.CalculateCost(adapter.Usage{InputTokens: 100_000, OutputTokens: 10_000}, 1)
	if small.TierIndex != 0 || !near(small.Credits, 0.30) {
		t.Fatalf("small tier = %+v, want tier 0 / 0.30", small)
	}
	// 300k input + 10k output -> tier 1 applies to ALL tokens: 0.3*4 + 0.01*20 = 1.40
	large := m.CalculateCost(adapter.Usage{InputTokens: 300_000, OutputTokens: 10_000}, 1)
	if large.TierIndex != 1 || !near(large.Credits, 1.40) {
		t.Fatalf("large tier = %+v, want tier 1 / 1.40", large)
	}
}

func TestProgressiveMarginalTiers(t *testing.T) {
	m := Model{
		Pricing: Pricing{
			PricingMode:     PricingPerMillion,
			InputPricePerM:  1.0,
			OutputPricePerM: 4.0,
			PriceMultiplier: 1.0,
			PricingTierMode: TierModeProgressive,
			PricingTiers: []PricingTier{
				{UpToTokens: 100_000, InputPricePerM: 1.0, OutputPricePerM: 4.0, ThinkingPricePerM: -1, CacheReadPricePerM: 0.1, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
				{UpToTokens: 0, InputPricePerM: 3.0, OutputPricePerM: 12.0, ThinkingPricePerM: -1, CacheReadPricePerM: 0.3, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
			},
		},
	}
	// 250k uncached input + 100k output:
	//   first 100k at 1.0/M = 0.10
	//   next  150k at 3.0/M = 0.45
	//   100k output at highest reached tier (12.0/M) = 1.20
	//   total = 1.75
	got := m.CalculateCost(adapter.Usage{InputTokens: 250_000, OutputTokens: 100_000}, 1)
	if got.TierIndex != 1 || !near(got.Credits, 1.75) {
		t.Fatalf("progressive cost = %+v, want tier 1 / 1.75", got)
	}
}

func TestPricingStoreRoundTripAndDefaults(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	p := f.provider(t, "Main")

	// Default create stays legacy with 1x multiplier and -1 inherited sub-rates.
	legacy, err := f.models.Create(ctx, CreateInput{
		ProviderID: p.ID, ModelID: "legacy-model", DisplayName: "Legacy", Enabled: true,
		Weights: Weights{Request: 1, InputToken: 0.5, OutputToken: 1.5},
	})
	if err != nil {
		t.Fatal(err)
	}
	loadedLegacy, err := f.models.ByID(ctx, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedLegacy.PricingMode != PricingLegacy || loadedLegacy.PriceMultiplier != 1 || loadedLegacy.ThinkingPricePerM != -1 {
		t.Fatalf("loaded legacy defaults = %+v", loadedLegacy.Pricing)
	}

	// Upgrade to per_million with custom tiers & prompt caching enabled.
	mode := PricingPerMillion
	inPrice, outPrice, readPrice, mult := 3.0, 15.0, 0.3, 1.5
	tierMode := TierModeProgressive
	tiers := []PricingTier{
		{UpToTokens: 200_000, InputPricePerM: 3.0, OutputPricePerM: 15.0, ThinkingPricePerM: -1, CacheReadPricePerM: 0.3, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
		{UpToTokens: 0, InputPricePerM: 6.0, OutputPricePerM: 30.0, ThinkingPricePerM: -1, CacheReadPricePerM: 0.6, CacheWritePricePerM: -1, CacheWrite1hPricePerM: -1},
	}
	cacheOn := true
	updated, err := f.models.Update(ctx, legacy.ID, Update{
		PricingMode:        &mode,
		InputPricePerM:     &inPrice,
		OutputPricePerM:    &outPrice,
		CacheReadPricePerM: &readPrice,
		PriceMultiplier:    &mult,
		PricingTierMode:    &tierMode,
		PricingTiers:       &tiers,
		EnablePromptCache:  &cacheOn,
	})
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := f.models.ByID(ctx, updated.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.PricingMode != PricingPerMillion || !reloaded.EnablePromptCache || reloaded.PricingTierMode != TierModeProgressive || len(reloaded.PricingTiers) != 2 {
		t.Fatalf("reloaded updated model = %+v", reloaded)
	}
	pub := toPublic(reloaded, Liveness{}, 1, nil)
	if pub.Pricing == nil || pub.Pricing.InputPricePerM != 3.0 || len(pub.Pricing.PricingTiers) != 2 {
		t.Fatalf("public pricing = %+v", pub.Pricing)
	}
}

func TestPricingTierJSONDefaultsAndInheritanceSemantics(t *testing.T) {
	// Partial tier JSON omitting sub-rates must default to -1 (inherit), NOT 0 (free),
	// while explicit 0 stays 0.
	var tiers []PricingTier
	raw := `[{"up_to_tokens":200000,"input_price_per_m":6,"output_price_per_m":30},{"up_to_tokens":0,"input_price_per_m":10,"output_price_per_m":40,"thinking_price_per_m":0}]`
	if err := json.Unmarshal([]byte(raw), &tiers); err != nil {
		t.Fatal(err)
	}
	if tiers[0].ThinkingPricePerM != -1 || tiers[0].CacheReadPricePerM != -1 || tiers[0].CacheWritePricePerM != -1 || tiers[0].CacheWrite1hPricePerM != -1 {
		t.Fatalf("omitted tier rates defaulted to non-inherit: %+v", tiers[0])
	}
	if tiers[1].ThinkingPricePerM != 0 {
		t.Fatalf("explicit 0 thinking price lost: %+v", tiers[1])
	}

	// Explicit model-level ThinkingPricePerM must NOT be clobbered by tier OutputPricePerM,
	// while inherited CacheReadPricePerM (-1) MUST follow tier InputPricePerM.
	m := Model{
		Pricing: Pricing{
			PricingMode:           PricingPerMillion,
			InputPricePerM:        3.0,
			OutputPricePerM:       15.0,
			ThinkingPricePerM:     8.0, // explicit model-level thinking rate
			CacheReadPricePerM:    -1,  // inherits input rate
			CacheWritePricePerM:   -1,  // inherits input rate
			CacheWrite1hPricePerM: -1,  // inherits cache write 5m
			PriceMultiplier:       1.0,
			PricingTierMode:       TierModeFlat,
			PricingTiers:          tiers,
		},
	}
	// Exact boundary: 200,000 hits tier 0 (up_to_tokens: 200000):
	//   100k cache read -> inherits tier 0 input = 6.0/M = 0.60
	//   100k cache write (5m=30k reported, 1h=20k reported, total=100k -> 20k at 1h=6/M + 80k at 5m=6/M = 0.60, NO tokens dropped!)
	//   100k thinking -> keeps model explicit 8.0/M = 0.80
	//   100k output -> tier 0 output 30.0/M = 3.00
	//   total = 5.00
	got := m.CalculateCost(adapter.Usage{
		InputTokens:           200_000,
		CacheReadTokens:       100_000,
		CacheCreationTokens:   100_000,
		CacheCreation5mTokens: 30_000,
		CacheCreation1hTokens: 20_000,
		OutputTokens:          100_000,
		ReasoningTokens:       100_000,
	}, 1)
	if got.TierIndex != 0 || !near(got.Credits, 5.0) {
		t.Fatalf("tier 0 boundary cost = %+v, want tier 0 / 5.00", got)
	}
	// Overflow guard on UnitsToMicros.
	if UnitsToMicros(1e20) != math.MaxInt64 {
		t.Fatalf("UnitsToMicros overflow = %d, want MaxInt64", UnitsToMicros(1e20))
	}
}
