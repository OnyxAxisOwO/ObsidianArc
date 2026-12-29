import { describe, expect, it } from 'vitest';
import {
  CAPABILITY_FILTERS,
  applyGroupMultiplier,
  filterModels,
  filterModelsByGroup,
  formatMultiplier,
  formatPrice,
  groupMultiplier,
  imagePriceMicros,
  initialGroupName,
  normalizeMultiplier,
  requestPriceMicros,
  resolveRates,
  tierBoundLabel,
  type PricingModel,
  type PricingQuote,
} from '../src/lib/pricing';

function model(overrides: Partial<PricingModel> = {}): PricingModel {
  return {
    api_name: 'alpha-chat',
    display_name: 'Alpha Chat',
    description: 'A cheap general model',
    avatar: '',
    usable: true,
    supports_reasoning: false,
    supports_images: false,
    supports_vision: false,
    supports_tools: false,
    supports_image_gen: false,
    supports_chat_image_gen: false,
    context_window: 128000,
    max_output_tokens: 4096,
    endpoints: ['/v1/chat/completions'],
    pricing: { mode: 'per_million', per_million: { input_per_m: 2, output_per_m: 6, thinking_per_m: 6, cache_read_per_m: 2, cache_write_per_m: 2, cache_write_1h_per_m: 2, request_price: 0 } },
    ...overrides,
  };
}

describe('resolveRates', () => {
  it('passes through resolved per-million rates and request fee', () => {
    const rates = resolveRates({
      mode: 'per_million',
      per_million: { input_per_m: 2, output_per_m: 10, thinking_per_m: 10, cache_read_per_m: 1, cache_write_per_m: 1.5, cache_write_1h_per_m: 3, request_price: 0.25 },
    });
    expect(rates).toEqual({
      mode: 'per_million', input: 2, output: 10, thinking: 10,
      cacheRead: 1, cacheWrite: 1.5, cacheWrite1h: 3, request: 0.25,
      tiered: false, tierMode: '', tiers: [],
    });
  });

  it('resolves -1 inheritance if a quote carries unresolved rates', () => {
    const rates = resolveRates({
      mode: 'per_million',
      per_million: { input_per_m: 2, output_per_m: 10, thinking_per_m: -1, cache_read_per_m: -1, cache_write_per_m: -1, cache_write_1h_per_m: -1, request_price: 0 },
    });
    expect(rates.thinking).toBe(10);
    expect(rates.cacheRead).toBe(2);
    expect(rates.cacheWrite).toBe(2);
    expect(rates.cacheWrite1h).toBe(2);
  });

  it('converts legacy per-1k weights to per-million display numbers', () => {
    const rates = resolveRates({
      mode: 'legacy',
      legacy: { request: 0.5, input_per_1k: 0.002, output_per_1k: 0.006, reasoning_per_1k: 0.004 },
    });
    expect(rates.mode).toBe('legacy');
    expect(rates.input).toBe(2);
    expect(rates.output).toBe(6);
    expect(rates.thinking).toBe(4);
    expect(rates.request).toBe(0.5);
    // Legacy billing has no separate cache rates, so they are not advertised.
    expect(rates.cacheRead).toBeNull();
    expect(rates.cacheWrite).toBeNull();
    expect(rates.cacheWrite1h).toBeNull();
  });

  it('formats legacy and per-million sample values identically and never rounds nonzero tiny rates to 0', () => {
    const legacy = resolveRates({
      mode: 'legacy',
      legacy: { request: 0, input_per_1k: 0.002, output_per_1k: 0.006, reasoning_per_1k: 0.006 },
    });
    const perMillion = resolveRates({
      mode: 'per_million',
      per_million: { input_per_m: 2, output_per_m: 6, thinking_per_m: 6, cache_read_per_m: 2, cache_write_per_m: 2, cache_write_1h_per_m: 2, request_price: 0 },
    });
    for (const field of ['input', 'output', 'thinking'] as const) {
      expect(formatPrice(legacy[field])).toBe(formatPrice(perMillion[field]));
    }
    expect(formatPrice(legacy.input)).toBe('2');
    expect(formatPrice(legacy.output)).toBe('6');
    expect(formatPrice(0.000001 * 1000)).toBe('0.001');
    expect(formatPrice(1e-7)).not.toBe('0');
    expect(formatPrice(0)).toBe('0');
    expect(formatPrice(-1)).toBe('0');
  });

  it('carries tiered pricing metadata for the card label', () => {
    const rates = resolveRates({
      mode: 'per_million',
      tiered: true,
      tier_mode: 'progressive',
      per_million: { input_per_m: 1, output_per_m: 2, thinking_per_m: 2, cache_read_per_m: 1, cache_write_per_m: 1, cache_write_1h_per_m: 1, request_price: 0 },
    });
    expect(rates.tiered).toBe(true);
    expect(rates.tierMode).toBe('progressive');
  });

  it('resolves every pricing tier and scales brackets with the group multiplier', () => {
    const rates = resolveRates({
      mode: 'per_million',
      tiered: true,
      tier_mode: 'flat',
      per_million: { input_per_m: 10, output_per_m: 20, thinking_per_m: 20, cache_read_per_m: 10, cache_write_per_m: 10, cache_write_1h_per_m: 10, request_price: 0 },
      tiers: [
        {
          up_to_tokens: 200000, input_price_per_m: 10, output_price_per_m: 20, thinking_price_per_m: 20,
          cache_read_price_per_m: 10, cache_write_per_m: 10, cache_write_1h_per_m: 10, request_price: 0, multiplier: 1,
        },
        {
          up_to_tokens: 0, input_price_per_m: 2, output_price_per_m: 4, thinking_price_per_m: 4,
          cache_read_price_per_m: 2, cache_write_per_m: 2, cache_write_1h_per_m: 2, request_price: 0.5, multiplier: 2,
        },
      ],
    });
    expect(rates.tiers).toHaveLength(2);
    expect(rates.tiers[0]).toEqual({
      upToTokens: 200000, input: 10, output: 20, thinking: 20,
      cacheRead: 10, cacheWrite: 10, cacheWrite1h: 10, request: 0,
    });
    expect(rates.tiers[1]).toEqual({
      upToTokens: 0, input: 2, output: 4, thinking: 4,
      cacheRead: 2, cacheWrite: 2, cacheWrite1h: 2, request: 0.5,
    });

    const slowed = applyGroupMultiplier(rates, 0.25);
    expect(slowed.tiers[0]?.input).toBe(2.5);
    expect(slowed.tiers[1]?.output).toBe(1);
    expect(slowed.tiers[1]?.cacheWrite1h).toBe(0.5);
    expect(slowed.tiers[1]?.request).toBe(0.125);
    expect(slowed.tiers[1]?.upToTokens).toBe(0);
  });

  it('labels tier bounds with exact input token counts', () => {
    expect(tierBoundLabel({ upToTokens: 4095 }, 0)).toBe('≤4095');
    expect(tierBoundLabel({ upToTokens: 4096 }, 0)).toBe('≤4096');
    expect(tierBoundLabel({ upToTokens: 4097 }, 0)).toBe('≤4097');
    expect(tierBoundLabel({ upToTokens: 200000 }, 0)).toBe('≤200000');
    expect(tierBoundLabel({ upToTokens: 0 }, 200000)).toBe('>200000');
    expect(tierBoundLabel({ upToTokens: 0 }, 0)).toBe('∞');
  });

  it('resolves -1 inheritance markers inside unresolved tiers', () => {
    const rates = resolveRates({
      mode: 'per_million',
      per_million: { input_per_m: 2, output_per_m: 8, thinking_per_m: 8, cache_read_per_m: 2, cache_write_per_m: 2, cache_write_1h_per_m: 2, request_price: 0 },
      tiers: [{
        up_to_tokens: 0, input_price_per_m: 2, output_price_per_m: 8, thinking_price_per_m: -1,
        cache_read_price_per_m: -1, cache_write_per_m: -1, cache_write_1h_per_m: -1, request_price: 0,
      }],
    });
    expect(rates.tiers[0]).toEqual({
      upToTokens: 0, input: 2, output: 8, thinking: 8,
      cacheRead: 2, cacheWrite: 2, cacheWrite1h: 2, request: 0,
    });
  });
});

describe('group multipliers', () => {
  const quote: PricingQuote = {
    mode: 'per_million',
    per_million: { input_per_m: 4, output_per_m: 20, thinking_per_m: 20, cache_read_per_m: 4, cache_write_per_m: 4, cache_write_1h_per_m: 4, request_price: 0.5 },
  };

  it('applies the group multiplier to token rates, caches and request fee', () => {
    const rates = applyGroupMultiplier(resolveRates(quote), 0.25);
    expect(rates.input).toBe(1);
    expect(rates.output).toBe(5);
    expect(rates.thinking).toBe(5);
    expect(rates.cacheRead).toBe(1);
    expect(rates.cacheWrite).toBe(1);
    expect(rates.cacheWrite1h).toBe(1);
    expect(rates.request).toBe(0.125);
  });

  it('treats non-positive or invalid multipliers as 1x, matching billing', () => {
    for (const bad of [0, -2, Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(normalizeMultiplier(bad)).toBe(1);
      expect(applyGroupMultiplier(resolveRates(quote), bad).input).toBe(4);
    }
    expect(normalizeMultiplier(0.05)).toBe(0.05);
    expect(groupMultiplier([{ name: 'Slow', billing_multiplier: 0.05 }, { name: 'Zero', billing_multiplier: 0 }], 'Slow')).toBe(0.05);
    expect(groupMultiplier([{ name: 'Zero', billing_multiplier: 0 }], 'Zero')).toBe(1);
    expect(groupMultiplier([], 'missing')).toBe(1);
  });

  it('formats a group chip multiplier without noisy trailing zeros', () => {
    expect(formatMultiplier(0.05)).toBe('0.05x');
    expect(formatMultiplier(1)).toBe('1x');
    expect(formatMultiplier(0.25)).toBe('0.25x');
    expect(formatMultiplier(0.00001)).toBe('0.00001x');
    expect(formatMultiplier(0)).toBe('1x');
  });

  it('settles an image price in whole micros the way the image billing path does', () => {
    // Per-million charges are first converted to micros at 1x, while legacy
    // keeps its raw precision until the settlement rounding after the group
    // multiplier. Both must land on the displayed price.
    expect(imagePriceMicros(0.005 * 0.3335, 2, 'per_million')).toBe(3336);
    expect(imagePriceMicros(0.001668, 2, 'per_million')).toBe(3336);
    expect(imagePriceMicros(0.000001 * 0.4, 2, 'per_million')).toBe(0);
    expect(imagePriceMicros(0.000001 * 0.6, 2, 'per_million')).toBe(2);
    expect(imagePriceMicros(0.005 * 0.3335, 2, 'legacy')).toBe(3335);
    expect(imagePriceMicros(0.000001 * 0.6, 2, 'legacy')).toBe(1);
    expect(imagePriceMicros(0, 2, 'per_million')).toBe(0);
  });

  it('settles an audio per-request price with the same micro rounding as an image', () => {
    // per_million bases arrive from CalculateCost(empty, 1) already rounded to
    // micros; legacy bases keep raw precision until the group multiplier.
    expect(requestPriceMicros(0.001668, 2, 'per_million')).toBe(3336);
    expect(requestPriceMicros(0.0016675, 2, 'legacy')).toBe(3335);
    expect(requestPriceMicros(0, 2, 'per_million')).toBe(0);
    expect(requestPriceMicros(0, 2, 'legacy')).toBe(0);
    expect(requestPriceMicros(0.0000006, 2, 'per_million')).toBe(2);
  });

  it('keeps a tiny chat request fee raw before the group multiplier', () => {
    const rates = resolveRates({
      mode: 'per_million',
      per_million: {
        input_per_m: 0, output_per_m: 0, thinking_per_m: 0,
        cache_read_per_m: 0, cache_write_per_m: 0, cache_write_1h_per_m: 0,
        request_price: 0.0000004,
      },
    });
    expect(rates.request).toBe(0.0000004);
    const scaled = applyGroupMultiplier(rates, 2);
    expect(scaled.request).toBe(0.0000008);
    expect(formatPrice(scaled.request)).toBe('0.000001');
  });

  it('picks the signed-in group, then the default group, then the first listed', () => {
    const base = { models: [], groups: [{ name: 'A', billing_multiplier: 1 }, { name: 'Default', billing_multiplier: 1 }], default_group: 'Default' };
    expect(initialGroupName({ ...base, current_group: { name: 'A', billing_multiplier: 0.5 } })).toBe('A');
    expect(initialGroupName(base)).toBe('Default');
    expect(initialGroupName({ models: [], groups: [{ name: 'A', billing_multiplier: 1 }], default_group: '' })).toBe('A');
    // An account whose group vanished has an empty current-group name; the
    // default group is the sane fallback rather than no chip at all.
    expect(initialGroupName({ ...base, current_group: { name: '', billing_multiplier: 0.5 } })).toBe('Default');
  });
});

describe('filterModels', () => {
  const models = [
    model({ api_name: 'alpha-chat', display_name: 'Alpha Chat', description: 'General assistant', supports_reasoning: true, supports_tools: true }),
    model({ api_name: 'vision-pro', display_name: 'Vision Pro', description: 'Sees pictures', supports_vision: true, supports_images: true }),
    model({ api_name: 'painter', display_name: 'Painter', description: 'Draws images', supports_image_gen: true }),
    model({ api_name: 'chat-painter', display_name: 'Chat Painter', description: 'Paints in chat', supports_chat_image_gen: true }),
  ];

  it('searches api_name, display name and description case-insensitively', () => {
    expect(filterModels(models, 'ALPHA').map((entry) => entry.api_name)).toEqual(['alpha-chat']);
    expect(filterModels(models, 'vision pro').map((entry) => entry.api_name)).toEqual(['vision-pro']);
    expect(filterModels(models, 'pictures').map((entry) => entry.api_name)).toEqual(['vision-pro']);
    expect(filterModels(models, '  ').map((entry) => entry.api_name)).toEqual(['alpha-chat', 'vision-pro', 'painter', 'chat-painter']);
    expect(filterModels(models, 'nope')).toEqual([]);
  });

  it('does not match omitted api_names as the literal undefined', () => {
    const viewOnly = model({
      display_name: 'View Only', description: 'Visible without permission', usable: false,
    });
    delete viewOnly.api_name;
    expect(filterModels([viewOnly], 'undefined')).toEqual([]);
    expect(filterModels([viewOnly], 'view only')).toHaveLength(1);
    expect(filterModels([viewOnly], 'permission')).toHaveLength(1);
  });

  it('filters by a group chip using the model reachable group names', () => {
    const publicA = model({ api_name: 'public-a', display_name: 'Public A', group_names: ['Default', 'Slow'] });
    const img = model({ api_name: 'img-openai', display_name: 'Image OpenAI', supports_image_gen: true, group_names: ['Default'] });
    const noGroups = model({ api_name: 'no-groups', display_name: 'No Groups' });
    delete noGroups.group_names;
    const rows = [publicA, img, noGroups];

    expect(filterModelsByGroup(rows, '').map((entry) => entry.api_name)).toEqual(['public-a', 'img-openai', 'no-groups']);
    expect(filterModelsByGroup(rows, 'Default').map((entry) => entry.api_name)).toEqual(['public-a', 'img-openai']);
    expect(filterModelsByGroup(rows, 'Slow').map((entry) => entry.api_name)).toEqual(['public-a']);
    // Search/capability filters intersect with the selected group's rows.
    expect(filterModelsByGroup(filterModels(rows, 'img'), 'Slow')).toEqual([]);
    expect(filterModelsByGroup(filterModels(rows, 'public'), 'Slow').map((entry) => entry.api_name)).toEqual(['public-a']);
  });

  it('combines capability filters with AND semantics', () => {
    expect(filterModels(models, '', ['reasoning']).map((entry) => entry.api_name)).toEqual(['alpha-chat']);
    expect(filterModels(models, '', ['vision']).map((entry) => entry.api_name)).toEqual(['vision-pro']);
    expect(filterModels(models, '', ['image']).map((entry) => entry.api_name)).toEqual(['painter', 'chat-painter']);
    expect(filterModels(models, '', ['reasoning', 'tools']).map((entry) => entry.api_name)).toEqual(['alpha-chat']);
    expect(filterModels(models, '', ['reasoning', 'vision'])).toEqual([]);
    expect(filterModels(models, 'painter', ['image']).map((entry) => entry.api_name)).toEqual(['painter', 'chat-painter']);
  });

  it('filters audio models by their real audio endpoints', () => {
    const audio = [
      model({ api_name: 'tts', display_name: 'TTS', endpoints: ['/v1/audio/speech'] }),
      model({ api_name: 'asr', display_name: 'ASR', endpoints: ['/v1/audio/transcriptions'] }),
      model({ api_name: 'both', display_name: 'Both', endpoints: ['/v1/audio/speech', '/v1/audio/transcriptions'] }),
      model({ api_name: 'chat', display_name: 'Chat', endpoints: ['/v1/chat/completions', '/v1/messages', '/v1/responses'] }),
    ];
    expect(CAPABILITY_FILTERS).toEqual(expect.arrayContaining(['speech', 'transcription']));
    expect(filterModels(audio, '', ['speech']).map((entry) => entry.api_name)).toEqual(['tts', 'both']);
    expect(filterModels(audio, '', ['transcription']).map((entry) => entry.api_name)).toEqual(['asr', 'both']);
    expect(filterModels(audio, '', ['speech', 'transcription']).map((entry) => entry.api_name)).toEqual(['both']);
    expect(filterModels(audio, '', ['speech']).map((entry) => entry.api_name)).not.toContain('chat');
  });
});
