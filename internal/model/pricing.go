package model

import (
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sort"
	"strings"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
)

// MicrosPerUnit is the fixed-point scale for wallet balances and cost records
// (1 currency/credit unit = 1,000,000 micros). Storing balances and charges in
// integer micros eliminates floating-point accumulation drift.
const MicrosPerUnit int64 = 1_000_000

const (
	MaxPricingTiers = 12
	MaxPricePerM    = 1_000_000
	MaxMultiplier   = 1000
)

type PricingMode string

const (
	PricingLegacy     PricingMode = "legacy"
	PricingPerMillion PricingMode = "per_million"
)

func (m PricingMode) Valid() bool {
	return m == PricingLegacy || m == PricingPerMillion
}

type TierMode string

const (
	TierModeFlat        TierMode = "flat"
	TierModeProgressive TierMode = "progressive"
)

func (m TierMode) Valid() bool {
	return m == TierModeFlat || m == TierModeProgressive
}

// PricingTier overrides per-million rates for requests whose input token count
// falls into this tier. UpToTokens == 0 marks the unbounded top bracket.
// A rate field < 0 inherits the model's base rate; Multiplier <= 0 means 1.0.
type PricingTier struct {
	UpToTokens            int     `json:"up_to_tokens"`
	InputPricePerM        float64 `json:"input_price_per_m"`
	OutputPricePerM       float64 `json:"output_price_per_m"`
	ThinkingPricePerM     float64 `json:"thinking_price_per_m"`
	CacheReadPricePerM    float64 `json:"cache_read_price_per_m"`
	CacheWritePricePerM   float64 `json:"cache_write_price_per_m"`
	CacheWrite1hPricePerM float64 `json:"cache_write_1h_price_per_m"`
	Multiplier            float64 `json:"multiplier,omitempty"`
}

// UnmarshalJSON defaults omitted tier rate fields to -1 (inherit from model's
// base rates) while preserving explicit 0 as free, so partial tier JSON never
// silently zeroes thinking or cache pricing.
func (t *PricingTier) UnmarshalJSON(data []byte) error {
	type rawTier struct {
		UpToTokens            int      `json:"up_to_tokens"`
		InputPricePerM        *float64 `json:"input_price_per_m"`
		OutputPricePerM       *float64 `json:"output_price_per_m"`
		ThinkingPricePerM     *float64 `json:"thinking_price_per_m"`
		CacheReadPricePerM    *float64 `json:"cache_read_price_per_m"`
		CacheWritePricePerM   *float64 `json:"cache_write_price_per_m"`
		CacheWrite1hPricePerM *float64 `json:"cache_write_1h_price_per_m"`
		Multiplier            float64  `json:"multiplier,omitempty"`
	}
	var raw rawTier
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*t = PricingTier{
		UpToTokens:            raw.UpToTokens,
		InputPricePerM:        -1,
		OutputPricePerM:       -1,
		ThinkingPricePerM:     -1,
		CacheReadPricePerM:    -1,
		CacheWritePricePerM:   -1,
		CacheWrite1hPricePerM: -1,
		Multiplier:            raw.Multiplier,
	}
	if raw.InputPricePerM != nil {
		t.InputPricePerM = *raw.InputPricePerM
	}
	if raw.OutputPricePerM != nil {
		t.OutputPricePerM = *raw.OutputPricePerM
	}
	if raw.ThinkingPricePerM != nil {
		t.ThinkingPricePerM = *raw.ThinkingPricePerM
	}
	if raw.CacheReadPricePerM != nil {
		t.CacheReadPricePerM = *raw.CacheReadPricePerM
	}
	if raw.CacheWritePricePerM != nil {
		t.CacheWritePricePerM = *raw.CacheWritePricePerM
	}
	if raw.CacheWrite1hPricePerM != nil {
		t.CacheWrite1hPricePerM = *raw.CacheWrite1hPricePerM
	}
	return nil
}

// Pricing configures per-million-token pricing, separate thinking and prompt
// cache rates, custom context tiers, and multipliers.
//
// Any rate field set to -1 inherits its parent rate:
//   - ThinkingPricePerM     -> OutputPricePerM
//   - CacheReadPricePerM    -> InputPricePerM
//   - CacheWritePricePerM   -> InputPricePerM
//   - CacheWrite1hPricePerM -> effective CacheWritePricePerM
type Pricing struct {
	PricingMode           PricingMode   `json:"pricing_mode"`
	InputPricePerM        float64       `json:"input_price_per_m"`
	OutputPricePerM       float64       `json:"output_price_per_m"`
	ThinkingPricePerM     float64       `json:"thinking_price_per_m"`
	CacheReadPricePerM    float64       `json:"cache_read_price_per_m"`
	CacheWritePricePerM   float64       `json:"cache_write_price_per_m"`
	CacheWrite1hPricePerM float64       `json:"cache_write_1h_price_per_m"`
	RequestPrice          float64       `json:"request_price"`
	PriceMultiplier       float64       `json:"price_multiplier"`
	PricingTierMode       TierMode      `json:"pricing_tier_mode"`
	PricingTiers          []PricingTier `json:"pricing_tiers,omitempty"`
}

// CostBreakdown is the itemized cost of one turn.
type CostBreakdown struct {
	Credits         float64 `json:"credits"`
	CostMicros      int64   `json:"cost_micros"`
	UncachedInput   float64 `json:"uncached_input"`
	CacheRead       float64 `json:"cache_read"`
	CacheWrite5m    float64 `json:"cache_write_5m"`
	CacheWrite1h    float64 `json:"cache_write_1h"`
	Output          float64 `json:"output"`
	Thinking        float64 `json:"thinking"`
	RequestFee      float64 `json:"request_fee"`
	TotalMultiplier float64 `json:"total_multiplier"`
	TierIndex       int     `json:"tier_index"`
}

var (
	ErrInvalidPricingMode = errors.New("model: pricing_mode must be legacy or per_million")
	ErrInvalidTierMode    = errors.New("model: pricing_tier_mode must be flat or progressive")
)

type resolvedRates struct {
	input                float64
	output               float64
	thinking             float64
	thinkingExplicit     bool
	cacheRead            float64
	cacheReadExplicit    bool
	cacheWrite5m         float64
	cacheWrite5mExplicit bool
	cacheWrite1h         float64
	cacheWrite1hExplicit bool
	tierMult             float64
}

func (p Pricing) baseRates() resolvedRates {
	input := max(0.0, p.InputPricePerM)
	output := max(0.0, p.OutputPricePerM)
	thinking := output
	thinkingExplicit := p.ThinkingPricePerM >= 0
	if thinkingExplicit {
		thinking = p.ThinkingPricePerM
	}
	cacheRead := input
	cacheReadExplicit := p.CacheReadPricePerM >= 0
	if cacheReadExplicit {
		cacheRead = p.CacheReadPricePerM
	}
	cacheWrite5m := input
	cacheWrite5mExplicit := p.CacheWritePricePerM >= 0
	if cacheWrite5mExplicit {
		cacheWrite5m = p.CacheWritePricePerM
	}
	cacheWrite1h := cacheWrite5m
	cacheWrite1hExplicit := p.CacheWrite1hPricePerM >= 0
	if cacheWrite1hExplicit {
		cacheWrite1h = p.CacheWrite1hPricePerM
	}
	return resolvedRates{
		input:                input,
		output:               output,
		thinking:             thinking,
		thinkingExplicit:     thinkingExplicit,
		cacheRead:            cacheRead,
		cacheReadExplicit:    cacheReadExplicit,
		cacheWrite5m:         cacheWrite5m,
		cacheWrite5mExplicit: cacheWrite5mExplicit,
		cacheWrite1h:         cacheWrite1h,
		cacheWrite1hExplicit: cacheWrite1hExplicit,
		tierMult:             1,
	}
}

func (r resolvedRates) applyTier(tier PricingTier) resolvedRates {
	out := r
	if tier.InputPricePerM >= 0 {
		out.input = tier.InputPricePerM
	}
	if tier.OutputPricePerM >= 0 {
		out.output = tier.OutputPricePerM
	}
	if tier.ThinkingPricePerM >= 0 {
		out.thinking = tier.ThinkingPricePerM
	} else if tier.OutputPricePerM >= 0 && !r.thinkingExplicit {
		// Keep thinking aligned with the tier's output rate only when the
		// model itself inherited thinking from output rather than setting an
		// explicit thinking rate.
		out.thinking = out.output
	}
	if tier.CacheReadPricePerM >= 0 {
		out.cacheRead = tier.CacheReadPricePerM
	} else if tier.InputPricePerM >= 0 && !r.cacheReadExplicit {
		out.cacheRead = out.input
	}
	if tier.CacheWritePricePerM >= 0 {
		out.cacheWrite5m = tier.CacheWritePricePerM
	} else if tier.InputPricePerM >= 0 && !r.cacheWrite5mExplicit {
		out.cacheWrite5m = out.input
	}
	if tier.CacheWrite1hPricePerM >= 0 {
		out.cacheWrite1h = tier.CacheWrite1hPricePerM
	} else if !r.cacheWrite1hExplicit && (tier.CacheWritePricePerM >= 0 || (tier.InputPricePerM >= 0 && !r.cacheWrite5mExplicit)) {
		out.cacheWrite1h = out.cacheWrite5m
	}
	if tier.Multiplier > 0 {
		out.tierMult = tier.Multiplier
	}
	return out
}

func (m Model) effectiveMultiplier(groupMultiplier float64) float64 {
	modelMult := m.PriceMultiplier
	if modelMult < 0 || math.IsNaN(modelMult) || math.IsInf(modelMult, 0) {
		modelMult = 1
	}
	// A zero-valued Model struct in legacy mode defaults to 1x so callers
	// constructing Model{Request: ...} without touching Pricing preserve exact
	// legacy charges.
	if modelMult == 0 && m.PricingMode != PricingPerMillion {
		modelMult = 1
	}
	if groupMultiplier <= 0 || math.IsNaN(groupMultiplier) || math.IsInf(groupMultiplier, 0) {
		groupMultiplier = 1
	}
	return modelMult * groupMultiplier
}

// CalculateCost computes the exact cost of one turn, honoring legacy weights,
// per-million pricing, prompt cache read/write (5m & 1h), thinking rates,
// flat or progressive context tiers, model multiplier, and group multiplier.
func (m Model) CalculateCost(usage adapter.Usage, groupMultiplier float64) CostBreakdown {
	mult := m.effectiveMultiplier(groupMultiplier)

	if m.PricingMode != PricingPerMillion {
		base := m.Request +
			float64(usage.InputTokens)*m.InputToken/1000 +
			float64(usage.OutputTokens)*m.OutputToken/1000 +
			float64(usage.ReasoningTokens)*m.ReasoningToken/1000
		total := math.Max(0, base*mult)
		return CostBreakdown{
			Credits:         total,
			CostMicros:      UnitsToMicros(total),
			RequestFee:      m.Request * mult,
			UncachedInput:   float64(usage.InputTokens) * m.InputToken / 1000 * mult,
			Output:          float64(usage.OutputTokens) * m.OutputToken / 1000 * mult,
			Thinking:        float64(usage.ReasoningTokens) * m.ReasoningToken / 1000 * mult,
			TotalMultiplier: mult,
			TierIndex:       -1,
		}
	}

	// Split prompt tokens into disjoint buckets: uncached, cache read, 5m write, 1h write.
	inputTotal := max(0, usage.InputTokens)
	cacheRead := min(max(0, usage.CacheReadTokens), inputTotal)
	cacheWriteTotal := min(max(0, usage.CacheCreationTokens), max(0, inputTotal-cacheRead))
	write1h := min(max(0, usage.CacheCreation1hTokens), cacheWriteTotal)
	// Every cache-creation token not explicitly billed at the 1h rate belongs
	// to the 5m write bucket so a partial breakdown never drops billable tokens.
	write5m := cacheWriteTotal - write1h
	uncached := max(0, inputTotal-cacheRead-cacheWriteTotal)
	outputTokens := max(0, usage.OutputTokens)
	thinkingTokens := max(0, usage.ReasoningTokens)

	base := m.Pricing.baseRates()
	tiers := sortPricingTiers(m.Pricing.PricingTiers)

	const perM = 1_000_000.0
	var out CostBreakdown
	out.TierIndex = -1
	out.RequestFee = max(0.0, m.RequestPrice)

	if len(tiers) == 0 || m.PricingTierMode != TierModeProgressive {
		// Flat tiering (or no tiers): pick the single matching context tier by
		// total input tokens and apply it to the entire turn.
		rates := base
		if len(tiers) > 0 {
			idx := selectFlatTier(tiers, inputTotal)
			out.TierIndex = idx
			rates = base.applyTier(tiers[idx])
		}
		effectiveMult := mult * rates.tierMult
		out.TotalMultiplier = effectiveMult
		out.UncachedInput = float64(uncached) / perM * rates.input * effectiveMult
		out.CacheRead = float64(cacheRead) / perM * rates.cacheRead * effectiveMult
		out.CacheWrite5m = float64(write5m) / perM * rates.cacheWrite5m * effectiveMult
		out.CacheWrite1h = float64(write1h) / perM * rates.cacheWrite1h * effectiveMult
		out.Output = float64(outputTokens) / perM * rates.output * effectiveMult
		out.Thinking = float64(thinkingTokens) / perM * rates.thinking * effectiveMult
		out.RequestFee = out.RequestFee * effectiveMult
	} else {
		// Progressive tiering: slice prompt tokens marginally across brackets,
		// allocating uncached / cache buckets proportionally inside each bracket
		// so order of blocks cannot skew billing. Output and thinking use the
		// highest reached bracket's rates.
		prevBound := 0
		highestIdx := 0
		highestRates := base.applyTier(tiers[0])
		remaining := inputTotal

		var uncachedShare, readShare, write5mShare, write1hShare float64
		if inputTotal > 0 {
			fTotal := float64(inputTotal)
			uncachedShare = float64(uncached) / fTotal
			readShare = float64(cacheRead) / fTotal
			write5mShare = float64(write5m) / fTotal
			write1hShare = float64(write1h) / fTotal
		}

		for i, tier := range tiers {
			rates := base.applyTier(tier)
			tierMult := mult * rates.tierMult
			if i == 0 {
				highestIdx = 0
				highestRates = rates
			}
			if remaining <= 0 {
				break
			}
			sliceTokens := remaining
			if tier.UpToTokens > 0 {
				width := max(0, tier.UpToTokens-prevBound)
				sliceTokens = min(remaining, width)
				prevBound = tier.UpToTokens
			}
			if sliceTokens > 0 {
				highestIdx = i
				highestRates = rates
				fSlice := float64(sliceTokens)
				out.UncachedInput += (fSlice * uncachedShare) / perM * rates.input * tierMult
				out.CacheRead += (fSlice * readShare) / perM * rates.cacheRead * tierMult
				out.CacheWrite5m += (fSlice * write5mShare) / perM * rates.cacheWrite5m * tierMult
				out.CacheWrite1h += (fSlice * write1hShare) / perM * rates.cacheWrite1h * tierMult
				remaining -= sliceTokens
			}
		}
		// Any tokens past the highest bounded tier (if no unbounded top tier was
		// configured) use the last tier's rates.
		if remaining > 0 {
			lastIdx := len(tiers) - 1
			rates := base.applyTier(tiers[lastIdx])
			tierMult := mult * rates.tierMult
			highestIdx = lastIdx
			highestRates = rates
			fSlice := float64(remaining)
			out.UncachedInput += (fSlice * uncachedShare) / perM * rates.input * tierMult
			out.CacheRead += (fSlice * readShare) / perM * rates.cacheRead * tierMult
			out.CacheWrite5m += (fSlice * write5mShare) / perM * rates.cacheWrite5m * tierMult
			out.CacheWrite1h += (fSlice * write1hShare) / perM * rates.cacheWrite1h * tierMult
		}

		out.TierIndex = highestIdx
		effectiveMult := mult * highestRates.tierMult
		out.TotalMultiplier = effectiveMult
		out.Output = float64(outputTokens) / perM * highestRates.output * effectiveMult
		out.Thinking = float64(thinkingTokens) / perM * highestRates.thinking * effectiveMult
		out.RequestFee = out.RequestFee * effectiveMult
	}

	rawTotal := math.Max(0, out.UncachedInput+out.CacheRead+out.CacheWrite5m+out.CacheWrite1h+out.Output+out.Thinking+out.RequestFee)
	out.CostMicros = UnitsToMicros(rawTotal)
	out.Credits = MicrosToUnits(out.CostMicros)
	return out
}

// ReservationEstimateFor estimates the maximum deposit needed before calling a
// provider, factoring in estimated prompt tokens, output ceiling, optional
// reasoning budget, and group billing multiplier.
func (m Model) ReservationEstimateFor(promptTokens, maxOutputTokens, reasoningBudget int, groupMultiplier float64) (tokens int64, credits float64, micros int64) {
	ceiling := DefaultMaxOutput
	if maxOutputTokens > 0 {
		ceiling = maxOutputTokens
	} else if m.MaxOutputTokens > 0 && m.MaxOutputTokens < DefaultMaxOutput {
		ceiling = m.MaxOutputTokens
	}
	if m.MaxOutputTokens > 0 && ceiling > m.MaxOutputTokens {
		ceiling = m.MaxOutputTokens
	}
	promptTokens = max(0, promptTokens)
	reasoningBudget = max(0, reasoningBudget)

	// Preserve exact legacy ReservationEstimate() math when called with no
	// prompt/reasoning hints and default group multiplier.
	if m.PricingMode != PricingPerMillion && promptTokens == 0 && reasoningBudget == 0 && (groupMultiplier <= 0 || groupMultiplier == 1) && (m.PriceMultiplier <= 0 || m.PriceMultiplier == 1) {
		c := m.Request + float64(ceiling)/1000*m.OutputToken
		return int64(ceiling), c, UnitsToMicros(c)
	}

	cost := m.CalculateCost(adapter.Usage{
		InputTokens:     promptTokens,
		OutputTokens:    ceiling,
		ReasoningTokens: reasoningBudget,
	}, groupMultiplier)
	return int64(promptTokens + ceiling + reasoningBudget), cost.Credits, cost.CostMicros
}

// UnitsToMicros converts a non-negative unit amount into exact integer micros.
func UnitsToMicros(units float64) int64 {
	if units <= 0 || math.IsNaN(units) || math.IsInf(units, 0) {
		return 0
	}
	scaled := math.Round(units * float64(MicrosPerUnit))
	if scaled >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(scaled)
}

// MicrosToUnits converts integer micros back to unit floating-point display.
func MicrosToUnits(micros int64) float64 {
	return float64(micros) / float64(MicrosPerUnit)
}

func selectFlatTier(tiers []PricingTier, inputTokens int) int {
	for i, tier := range tiers {
		if tier.UpToTokens == 0 || inputTokens <= tier.UpToTokens {
			return i
		}
	}
	return len(tiers) - 1
}

func sortPricingTiers(in []PricingTier) []PricingTier {
	if len(in) == 0 {
		return nil
	}
	out := make([]PricingTier, len(in))
	copy(out, in)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].UpToTokens, out[j].UpToTokens
		if a == 0 && b == 0 {
			return false
		}
		if a == 0 {
			return false
		}
		if b == 0 {
			return true
		}
		return a < b
	})
	return out
}

func normalizePricing(p Pricing) (Pricing, error) {
	mode := PricingMode(strings.TrimSpace(string(p.PricingMode)))
	if mode == "" {
		mode = PricingLegacy
	}
	if !mode.Valid() {
		return Pricing{}, ErrInvalidPricingMode
	}
	p.PricingMode = mode

	tierMode := TierMode(strings.TrimSpace(string(p.PricingTierMode)))
	if tierMode == "" {
		tierMode = TierModeFlat
	}
	if !tierMode.Valid() {
		return Pricing{}, ErrInvalidTierMode
	}
	p.PricingTierMode = tierMode

	p.InputPricePerM = clampPrice(p.InputPricePerM, false)
	p.OutputPricePerM = clampPrice(p.OutputPricePerM, false)
	p.ThinkingPricePerM = clampPrice(p.ThinkingPricePerM, true)
	p.CacheReadPricePerM = clampPrice(p.CacheReadPricePerM, true)
	p.CacheWritePricePerM = clampPrice(p.CacheWritePricePerM, true)
	p.CacheWrite1hPricePerM = clampPrice(p.CacheWrite1hPricePerM, true)
	p.RequestPrice = clampPrice(p.RequestPrice, false)
	p.PriceMultiplier = clampMultiplier(p.PriceMultiplier)
	p.PricingTiers = normalizePricingTiers(p.PricingTiers)
	return p, nil
}

func DefaultPricing() Pricing {
	return Pricing{
		PricingMode:           PricingLegacy,
		ThinkingPricePerM:     -1,
		CacheReadPricePerM:    -1,
		CacheWritePricePerM:   -1,
		CacheWrite1hPricePerM: -1,
		PriceMultiplier:       1,
		PricingTierMode:       TierModeFlat,
	}
}

func defaultPricing() Pricing { return DefaultPricing() }

func (p Pricing) isZero() bool {
	return p.PricingMode == "" &&
		p.InputPricePerM == 0 &&
		p.OutputPricePerM == 0 &&
		p.ThinkingPricePerM == 0 &&
		p.CacheReadPricePerM == 0 &&
		p.CacheWritePricePerM == 0 &&
		p.CacheWrite1hPricePerM == 0 &&
		p.RequestPrice == 0 &&
		p.PriceMultiplier == 0 &&
		p.PricingTierMode == "" &&
		len(p.PricingTiers) == 0
}

func clampPrice(v float64, allowInherit bool) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		if allowInherit {
			return -1
		}
		return 0
	}
	if v < 0 {
		if allowInherit {
			return -1
		}
		return 0
	}
	if v > MaxPricePerM {
		return MaxPricePerM
	}
	return v
}

func clampMultiplier(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 1
	}
	if v > MaxMultiplier {
		return MaxMultiplier
	}
	return v
}

func normalizePricingTiers(in []PricingTier) []PricingTier {
	if len(in) == 0 {
		return nil
	}
	out := make([]PricingTier, 0, min(len(in), MaxPricingTiers))
	for _, tier := range in {
		if len(out) >= MaxPricingTiers {
			break
		}
		tier.UpToTokens = max(0, tier.UpToTokens)
		tier.InputPricePerM = clampPrice(tier.InputPricePerM, true)
		tier.OutputPricePerM = clampPrice(tier.OutputPricePerM, true)
		tier.ThinkingPricePerM = clampPrice(tier.ThinkingPricePerM, true)
		tier.CacheReadPricePerM = clampPrice(tier.CacheReadPricePerM, true)
		tier.CacheWritePricePerM = clampPrice(tier.CacheWritePricePerM, true)
		tier.CacheWrite1hPricePerM = clampPrice(tier.CacheWrite1hPricePerM, true)
		if math.IsNaN(tier.Multiplier) || math.IsInf(tier.Multiplier, 0) || tier.Multiplier < 0 {
			tier.Multiplier = 0
		} else if tier.Multiplier > MaxMultiplier {
			tier.Multiplier = MaxMultiplier
		}
		out = append(out, tier)
	}
	return sortPricingTiers(out)
}

func encodePricingTiers(tiers []PricingTier) string {
	if len(tiers) == 0 {
		return ""
	}
	encoded, err := json.Marshal(tiers)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func decodePricingTiers(modelID, raw string) []PricingTier {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []PricingTier
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		slog.Warn("model pricing tiers do not decode; base rates apply", "model", modelID, "error", err)
		return nil
	}
	return normalizePricingTiers(out)
}
