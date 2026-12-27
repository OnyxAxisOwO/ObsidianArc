// Wire shapes and display arithmetic for the model square.
//
// Kept pure and free of Vue so the pricing rules — inheritance, legacy per-1k
// conversion, group multiplier and the never-show-zero rounding — can be
// tested without mounting the page. The server sends rates already effective
// at a group multiplier of 1; multiplying by the selected group's multiplier
// makes the card match what billing actually charges that group.

export type PricingMode = 'legacy' | 'per_million';
export type TierMode = 'flat' | 'progressive';

export interface PricingQuotePerMillion {
  input_per_m: number;
  output_per_m: number;
  thinking_per_m: number;
  cache_read_per_m: number;
  cache_write_per_m: number;
  cache_write_1h_per_m: number;
  request_price: number;
}

export interface PricingQuoteLegacy {
  request: number;
  input_per_1k: number;
  output_per_1k: number;
  reasoning_per_1k: number;
}

export interface PricingQuoteTier {
  up_to_tokens: number;
  input_price_per_m: number;
  output_price_per_m: number;
  thinking_price_per_m: number;
  cache_read_price_per_m: number;
  cache_write_per_m: number;
  cache_write_1h_per_m: number;
  request_price: number;
  multiplier?: number;
}

export interface PricingQuote {
  mode: PricingMode;
  per_million?: PricingQuotePerMillion;
  legacy?: PricingQuoteLegacy;
  tiered?: boolean;
  tier_mode?: TierMode;
  tiers?: PricingQuoteTier[];
  /** Per-image base at group multiplier 1; absent when no image endpoint applies. */
  image_request_price?: number;
  /** Per-request audio base at group multiplier 1; absent when no audio endpoint applies. */
  audio_request_price?: number;
}

export interface PricingModel {
  /** Omitted on view-only rows, which have no copyable public id. */
  api_name?: string;
  display_name: string;
  description: string;
  avatar: string;
  usable: boolean;
  supports_reasoning: boolean;
  supports_images: boolean;
  supports_vision: boolean;
  supports_streaming?: boolean;
  supports_system_prompt?: boolean;
  supports_tools: boolean;
  supports_image_gen: boolean;
  supports_chat_image_gen: boolean;
  emulate_tools?: boolean;
  context_window: number;
  max_output_tokens: number;
  reasoning_tiers?: { id: string; name: string }[];
  /** Published groups that can reach this model, for the group switcher. */
  group_names?: string[];
  endpoints: string[];
  pricing: PricingQuote;
}

export interface PricingGroup {
  name: string;
  billing_multiplier: number;
}

export interface PricingResponse {
  models: PricingModel[];
  groups: PricingGroup[];
  default_group: string;
  current_group?: PricingGroup | null;
}

export interface ResolvedTier {
  upToTokens: number;
  input: number;
  output: number;
  thinking: number;
  cacheRead: number;
  cacheWrite: number;
  cacheWrite1h: number;
  request: number;
}

export interface ResolvedRates {
  mode: PricingMode;
  /** Token rates are always per 1M tokens; legacy per-1k weights are scaled. */
  input: number;
  output: number;
  thinking: number;
  /** Null for legacy models, which have no separate cache rates. */
  cacheRead: number | null;
  cacheWrite: number | null;
  cacheWrite1h: number | null;
  request: number;
  tiered: boolean;
  tierMode: TierMode | '';
  tiers: ResolvedTier[];
}

/** Mirrors quota.Service.BillingFor: a missing or non-positive multiplier is 1x. */
export function normalizeMultiplier(value: unknown): number {
  const multiplier = typeof value === 'number' ? value : Number(value);
  if (!Number.isFinite(multiplier) || multiplier <= 0) return 1;
  return multiplier;
}

const nonNegative = (value: number): number => (Number.isFinite(value) && value > 0 ? value : 0);

export function resolveRates(quote: PricingQuote): ResolvedRates {
  if (quote.mode === 'per_million' && quote.per_million) {
    const p = quote.per_million;
    const input = nonNegative(p.input_per_m);
    const output = nonNegative(p.output_per_m);
    // The server resolves inherited (-1) rates before sending, but resolving
    // them here too keeps an unresolved quote from ever displaying negative
    // prices.
    const thinking = p.thinking_per_m < 0 ? output : nonNegative(p.thinking_per_m);
    const cacheRead = p.cache_read_per_m < 0 ? input : nonNegative(p.cache_read_per_m);
    const cacheWrite = p.cache_write_per_m < 0 ? input : nonNegative(p.cache_write_per_m);
    const cacheWrite1h = p.cache_write_1h_per_m < 0 ? cacheWrite : nonNegative(p.cache_write_1h_per_m);
    // Each bracket arrives already resolved at group multiplier 1, including
    // its model/tier multiplier and inherited rates; resolving -1 markers here
    // too (thinking -> output, cache -> input) keeps an unresolved tier from
    // displaying negative prices.
    const tiers: ResolvedTier[] = (quote.tiers ?? []).map((tier) => {
      const tierInput = nonNegative(tier.input_price_per_m);
      const tierOutput = nonNegative(tier.output_price_per_m);
      const tierThinking = tier.thinking_price_per_m < 0 ? tierOutput : nonNegative(tier.thinking_price_per_m);
      const tierCacheRead = tier.cache_read_price_per_m < 0 ? tierInput : nonNegative(tier.cache_read_price_per_m);
      const tierCacheWrite = tier.cache_write_per_m < 0 ? tierInput : nonNegative(tier.cache_write_per_m);
      const tierCacheWrite1h = tier.cache_write_1h_per_m < 0 ? tierCacheWrite : nonNegative(tier.cache_write_1h_per_m);
      return {
        upToTokens: Math.max(0, Math.trunc(tier.up_to_tokens) || 0),
        input: tierInput,
        output: tierOutput,
        thinking: tierThinking,
        cacheRead: tierCacheRead,
        cacheWrite: tierCacheWrite,
        cacheWrite1h: tierCacheWrite1h,
        request: nonNegative(tier.request_price),
      };
    });
    const tiered = !!quote.tiered || tiers.length > 0;
    return {
      mode: 'per_million',
      input, output, thinking, cacheRead, cacheWrite, cacheWrite1h,
      request: nonNegative(p.request_price),
      tiered,
      tierMode: tiered ? (quote.tier_mode ?? 'flat') : '',
      tiers,
    };
  }
  const legacy = quote.legacy ?? { request: 0, input_per_1k: 0, output_per_1k: 0, reasoning_per_1k: 0 };
  return {
    mode: 'legacy',
    // Legacy weights are charged per 1,000 tokens, so scaling by 1,000 puts
    // them in the same per-1M unit as per_million quotes.
    input: nonNegative(legacy.input_per_1k) * 1000,
    output: nonNegative(legacy.output_per_1k) * 1000,
    thinking: nonNegative(legacy.reasoning_per_1k) * 1000,
    cacheRead: null,
    cacheWrite: null,
    cacheWrite1h: null,
    request: nonNegative(legacy.request),
    tiered: false,
    tierMode: '',
    tiers: [],
  };
}

export function applyGroupMultiplier(rates: ResolvedRates, multiplier: number): ResolvedRates {
  const mult = normalizeMultiplier(multiplier);
  const scale = (value: number): number => value * mult;
  return {
    ...rates,
    input: scale(rates.input),
    output: scale(rates.output),
    thinking: scale(rates.thinking),
    cacheRead: rates.cacheRead === null ? null : scale(rates.cacheRead),
    cacheWrite: rates.cacheWrite === null ? null : scale(rates.cacheWrite),
    cacheWrite1h: rates.cacheWrite1h === null ? null : scale(rates.cacheWrite1h),
    request: scale(rates.request),
    tiers: rates.tiers.map((tier) => ({
      ...tier,
      input: scale(tier.input),
      output: scale(tier.output),
      thinking: scale(tier.thinking),
      cacheRead: scale(tier.cacheRead),
      cacheWrite: scale(tier.cacheWrite),
      cacheWrite1h: scale(tier.cacheWrite1h),
      request: scale(tier.request),
    })),
  };
}

export function formatPrice(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0';
  const rounded = Number(value.toFixed(6));
  if (rounded > 0) return String(rounded);
  // A truly tiny legacy weight must not round to "0" and read as free.
  return value.toPrecision(2);
}

const MICROS_PER_UNIT = 1_000_000;

function unitsToMicros(value: number): number {
  if (!Number.isFinite(value) || value <= 0) return 0;
  return Math.round(value * MICROS_PER_UNIT);
}

export function microsToUnits(micros: number): number {
  return micros / MICROS_PER_UNIT;
}

// Mirrors the single-request settlement path shared by image and audio calls:
// CalculateCost(empty, 1).Credits is already rounded to whole micros for
// per_million quotes but keeps raw precision for legacy weights, and the
// settlement scales that base by the group multiplier before the one final
// conversion to micros.
export function requestPriceMicros(baseRequest: number, multiplier: number, mode: PricingMode): number {
  const base = nonNegative(baseRequest);
  const perRequest = mode === 'per_million' ? unitsToMicros(base) / MICROS_PER_UNIT : base;
  return unitsToMicros(perRequest * normalizeMultiplier(multiplier));
}

export function imagePriceMicros(baseRequest: number, multiplier: number, mode: PricingMode): number {
  return requestPriceMicros(baseRequest, multiplier, mode);
}

export function tierBoundLabel(tier: { upToTokens: number }, previousUpTo: number): string {
  // Billing selects flat brackets with inputTokens <= upToTokens, so a rounded
  // "4.1k" label would put 4097 tokens on the wrong side of the boundary.
  if (tier.upToTokens > 0) return `≤${Math.trunc(tier.upToTokens)}`;
  if (previousUpTo > 0) return `>${Math.trunc(previousUpTo)}`;
  return '∞';
}

export function formatMultiplier(value: number): string {
  const multiplier = normalizeMultiplier(value);
  // Significant digits keep legal small multipliers such as 0.00001 from
  // collapsing to "0x" after fixed-decimal rounding.
  return `${String(Number(multiplier.toPrecision(6)))}x`;
}

export const CAPABILITY_FILTERS = ['reasoning', 'vision', 'tools', 'image', 'speech', 'transcription'] as const;
export type CapabilityFilter = (typeof CAPABILITY_FILTERS)[number];

export function hasCapability(model: PricingModel, capability: CapabilityFilter): boolean {
  switch (capability) {
    case 'reasoning': return model.supports_reasoning;
    case 'vision': return model.supports_vision;
    case 'tools': return model.supports_tools;
    case 'image': return model.supports_image_gen || model.supports_chat_image_gen;
    case 'speech': return model.endpoints.includes('/v1/audio/speech');
    case 'transcription': return model.endpoints.includes('/v1/audio/transcriptions');
  }
}

export function filterModels(
  models: readonly PricingModel[],
  query: string,
  capabilities: readonly CapabilityFilter[] = [],
): PricingModel[] {
  const needle = query.trim().toLowerCase();
  return models.filter((model) => {
    if (needle) {
      const haystack = `${model.api_name ?? ''}\n${model.display_name}\n${model.description}`.toLowerCase();
      if (!haystack.includes(needle)) return false;
    }
    return capabilities.every((capability) => hasCapability(model, capability));
  });
}

// The group chip selects a group as well as its multiplier: only models that
// group can reach are cards in that view. An empty group name keeps every row
// (the no-group filter), while a named group needs an explicit group_names hit.
export function filterModelsByGroup(models: readonly PricingModel[], groupName: string): PricingModel[] {
  if (!groupName) return [...models];
  return models.filter((model) => (model.group_names ?? []).includes(groupName));
}

export function initialGroupName(response: PricingResponse): string {
  if (response.current_group?.name) return response.current_group.name;
  if (response.default_group) return response.default_group;
  return response.groups[0]?.name ?? '';
}

export function groupMultiplier(groups: readonly PricingGroup[], name: string): number {
  return normalizeMultiplier(groups.find((group) => group.name === name)?.billing_multiplier);
}
