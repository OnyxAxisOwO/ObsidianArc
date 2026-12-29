import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createApp, h, nextTick, type App } from 'vue';
import { createMemoryHistory, createRouter, RouterView, type RouteLocationNormalized, type Router } from 'vue-router';
import { changeLanguage, t } from '../src/composables/useI18n';
import PricingView from '../src/views/PricingView.vue';
import { adopt, currentUser, forget, site, siteInfo } from '../src/stores/session';
import type { PricingResponse } from '../src/lib/pricing';
import { makeAccount } from './fixtures/account';

const { writeText } = vi.hoisted(() => ({ writeText: vi.fn(async () => undefined) }));

const SQUARE: PricingResponse = {
  models: [
    {
      api_name: 'alpha-model', display_name: 'Alpha Model', description: 'Reasons well', avatar: '', usable: true,
      supports_reasoning: true, supports_images: false, supports_vision: false, supports_tools: true,
      supports_image_gen: false, supports_chat_image_gen: false, context_window: 128000, max_output_tokens: 4096,
      group_names: ['Default', 'Slow'],
      endpoints: ['/v1/chat/completions', '/v1/messages', '/v1/responses'],
      pricing: {
        mode: 'per_million',
        per_million: { input_per_m: 4, output_per_m: 20, thinking_per_m: 20, cache_read_per_m: 4, cache_write_per_m: 4, cache_write_1h_per_m: 4, request_price: 0 },
      },
    },
    {
      api_name: 'legacy-model', display_name: 'Legacy Model', description: 'Old weights', avatar: '', usable: true,
      supports_reasoning: false, supports_images: false, supports_vision: false, supports_tools: false,
      supports_image_gen: false, supports_chat_image_gen: false, context_window: 32000, max_output_tokens: 2048,
      group_names: ['Default', 'Slow'],
      endpoints: ['/v1/chat/completions'],
      pricing: { mode: 'legacy', legacy: { request: 0.5, input_per_1k: 0.002, output_per_1k: 0.006, reasoning_per_1k: 0.006 } },
    },
  ],
  groups: [{ name: 'Default', billing_multiplier: 1 }, { name: 'Slow', billing_multiplier: 0.5 }],
  default_group: 'Default',
};

const TIERED: PricingResponse = {
  models: [{
    api_name: 'tiered-model', display_name: 'Tiered Model', description: 'Bracketed', avatar: '', usable: true,
    supports_reasoning: false, supports_images: false, supports_vision: false, supports_tools: false,
    supports_image_gen: false, supports_chat_image_gen: false, context_window: 1000000, max_output_tokens: 4096,
    group_names: ['Default', 'Slow'],
    endpoints: ['/v1/chat/completions'],
    pricing: {
      mode: 'per_million', tiered: true, tier_mode: 'flat',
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
    },
  }],
  groups: [{ name: 'Default', billing_multiplier: 1 }, { name: 'Slow', billing_multiplier: 0.5 }],
  default_group: 'Default',
};

const GROUPED: PricingResponse = {
  models: [
    { ...SQUARE.models[0]!, api_name: 'public-a', display_name: 'Public A', group_names: ['Default', 'Slow'] },
    { ...TIERED.models[0]!, api_name: 'tiered-t', display_name: 'Tiered T', group_names: ['Default', 'Slow'] },
    {
      ...SQUARE.models[0]!, api_name: 'img-openai', display_name: 'Image OpenAI', supports_image_gen: true,
      group_names: ['Default'],
      endpoints: ['/v1/chat/completions', '/v1/messages', '/v1/responses', '/v1/images/generations', '/v1/images/edits'],
      pricing: {
        mode: 'per_million',
        image_request_price: 0.5,
        per_million: { input_per_m: 4, output_per_m: 20, thinking_per_m: 20, cache_read_per_m: 4, cache_write_per_m: 4, cache_write_1h_per_m: 4, request_price: 0.5 },
      },
    },
  ],
  groups: [{ name: 'Default', billing_multiplier: 1 }, { name: 'Slow', billing_multiplier: 0.5 }],
  default_group: 'Default',
};

const AUDIO: PricingResponse = {
  models: [
    {
      ...SQUARE.models[0]!, api_name: 'voice-tts', display_name: 'Voice TTS',
      group_names: ['Default', 'Double'],
      endpoints: ['/v1/audio/speech'],
      pricing: {
        mode: 'per_million', tiered: true, tier_mode: 'flat',
        audio_request_price: 0.001668,
        per_million: {
          input_per_m: 1, output_per_m: 2, thinking_per_m: 2,
          cache_read_per_m: 1, cache_write_per_m: 1, cache_write_1h_per_m: 1, request_price: 0.005,
        },
        tiers: [
          {
            up_to_tokens: 4096, input_price_per_m: 1, output_price_per_m: 2, thinking_price_per_m: 2,
            cache_read_price_per_m: 1, cache_write_per_m: 1, cache_write_1h_per_m: 1, request_price: 0.005, multiplier: 1,
          },
          {
            up_to_tokens: 0, input_price_per_m: 2, output_price_per_m: 4, thinking_price_per_m: 4,
            cache_read_price_per_m: 2, cache_write_per_m: 2, cache_write_1h_per_m: 2, request_price: 0.02, multiplier: 4,
          },
        ],
      },
    },
    {
      ...SQUARE.models[0]!, api_name: 'voice-asr', display_name: 'Voice ASR',
      group_names: ['Default', 'Double'],
      endpoints: ['/v1/audio/transcriptions'],
      pricing: {
        mode: 'legacy', audio_request_price: 0.0016675,
        legacy: { request: 0.01, input_per_1k: 0, output_per_1k: 0, reasoning_per_1k: 0 },
      },
    },
    {
      ...SQUARE.models[0]!, api_name: 'voice-both', display_name: 'Voice Both',
      group_names: ['Default', 'Double'],
      endpoints: ['/v1/audio/speech', '/v1/audio/transcriptions'],
      pricing: {
        mode: 'per_million', audio_request_price: 0,
        per_million: {
          input_per_m: 0, output_per_m: 0, thinking_per_m: 0,
          cache_read_per_m: 0, cache_write_per_m: 0, cache_write_1h_per_m: 0, request_price: 0,
        },
      },
    },
    {
      ...SQUARE.models[0]!, api_name: 'voice-image', display_name: 'Voice Image',
      supports_image_gen: true,
      group_names: ['Default', 'Double'],
      endpoints: ['/v1/audio/speech', '/v1/images/generations', '/v1/images/edits'],
      pricing: {
        mode: 'per_million', audio_request_price: 0.5, image_request_price: 0.5,
        per_million: {
          input_per_m: 1, output_per_m: 2, thinking_per_m: 2,
          cache_read_per_m: 1, cache_write_per_m: 1, cache_write_1h_per_m: 1, request_price: 0.5,
        },
      },
    },
    {
      ...SQUARE.models[0]!, api_name: 'chat-stays', display_name: 'Chat Stays',
      group_names: ['Default', 'Double'],
      endpoints: ['/v1/chat/completions', '/v1/messages', '/v1/responses'],
    },
  ],
  groups: [{ name: 'Default', billing_multiplier: 1 }, { name: 'Double', billing_multiplier: 2 }],
  default_group: 'Double',
};

let app: App | undefined;
let host: HTMLElement;
let router: Router;

beforeEach(async () => {
  await changeLanguage('en');
  host = document.createElement('div');
  document.body.append(host);
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  writeText.mockReset();
  writeText.mockImplementation(async () => undefined);
  site.value = { ...siteInfo.value, pricing_enabled: true, pricing_public: true };
});

afterEach(() => {
  app?.unmount();
  app = undefined;
  site.value = null;
  forget();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function stubPricing(status = 200, body: unknown = SQUARE): void {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })));
}

async function mount(
  path = '/pricing',
  routes?: Parameters<typeof createRouter>[0]['routes'],
  before?: (to: RouteLocationNormalized) => boolean | void,
): Promise<void> {
  router = createRouter({
    history: createMemoryHistory(),
    routes: routes ?? [
      { path: '/pricing', component: PricingView },
      { path: '/login', component: { render: () => null } },
      { path: '/', component: { render: () => null } },
    ],
  });
  if (before) router.beforeEach(before);
  await router.push(path);
  await router.isReady();
  app = createApp({ render: () => h(RouterView) });
  app.use(router);
  app.mount(host);
  if (path === '/pricing') {
    await vi.waitFor(() => expect(host.querySelector('.oa-pricing-card, .oa-pricing-state')).not.toBeNull());
  }
}

async function mountPricing(body: unknown = SQUARE): Promise<void> {
  stubPricing(200, body);
  await mount();
  await vi.waitFor(() => expect(host.querySelector('.oa-pricing-card')).not.toBeNull());
}

function cards(): HTMLElement[] {
  return [...host.querySelectorAll<HTMLElement>('.oa-pricing-card')];
}

function cardNamed(name: string): HTMLElement {
  const found = cards().find((card) => card.querySelector('.oa-pricing-card-name')?.textContent?.trim() === name);
  if (!found) throw new Error(`card not found: ${name}`);
  return found;
}

function mapRateRows(container: Element | null): Record<string, string> {
  const out: Record<string, string> = {};
  if (!container) return out;
  for (const row of container.querySelectorAll('.oa-pricing-rate')) {
    out[row.querySelector('dt')?.textContent?.trim() ?? ''] = row.querySelector('dd')?.textContent?.trim() ?? '';
  }
  return out;
}

function ratesOf(card: HTMLElement): Record<string, string> {
  return mapRateRows(card);
}

function imageRate(card: HTMLElement): string | null {
  const row = card.querySelector('.oa-pricing-image .oa-pricing-rate');
  if (!row) return null;
  return `${row.querySelector('dt')?.textContent?.trim()}=${row.querySelector('dd')?.textContent?.trim()}`;
}

function audioRate(card: HTMLElement): string | null {
  const row = card.querySelector('.oa-pricing-audio .oa-pricing-rate');
  if (!row) return null;
  return `${row.querySelector('dt')?.textContent?.trim()}=${row.querySelector('dd')?.textContent?.trim()}`;
}

function badgesOf(card: HTMLElement): string[] {
  return [...card.querySelectorAll('.oa-pricing-badges .oa-pricing-badge')]
    .map((badge) => badge.textContent?.trim() ?? '');
}

function rateGroups(card: HTMLElement): Array<{ bound: string; rates: Record<string, string>; request: string | null }> {
  return [...card.querySelectorAll<HTMLElement>('.oa-pricing-rates-block')].map((block) => {
    const bound = block.querySelector('.oa-pricing-tier-bound')?.textContent?.trim() ?? '';
    const tokenList = [...block.querySelectorAll('dl.oa-pricing-rates')]
      .find((dl) => !dl.classList.contains('oa-pricing-request')) ?? null;
    const requestRow = block.querySelector('.oa-pricing-request .oa-pricing-rate');
    const request = requestRow
      ? `${requestRow.querySelector('dt')?.textContent?.trim()}=${requestRow.querySelector('dd')?.textContent?.trim()}`
      : null;
    return { bound, rates: mapRateRows(tokenList), request };
  });
}

function withoutApiName(entry: PricingResponse['models'][number]): PricingResponse['models'][number] {
  const copy = { ...entry };
  delete copy.api_name;
  return copy;
}

function chipNamed(text: string): HTMLButtonElement {
  const found = [...host.querySelectorAll<HTMLButtonElement>('.oa-pricing-chip')]
    .find((chip) => chip.textContent?.trim().startsWith(text));
  if (!found) throw new Error(`chip not found: ${text}`);
  return found;
}

describe('the model square page', () => {
  it('draws both pricing modes and scales prices when another group chip is selected', async () => {
    await mountPricing();

    expect(ratesOf(cardNamed('Alpha Model'))).toEqual({
      Input: '4', Output: '20', 'Cache read / write': '4 / 4',
    });
    expect(cardNamed('Alpha Model').textContent).toContain('OpenAI');
    expect(cardNamed('Alpha Model').textContent).toContain('Anthropic');
    expect(cardNamed('Alpha Model').textContent).toContain('128k');
    // Legacy per-1k weights are shown as per-1M numbers, never as zero.
    expect(ratesOf(cardNamed('Legacy Model'))).toEqual({
      Input: '2', Output: '6', Thinking: '6', 'Per request': '0.5',
    });

    chipNamed('Slow').click();
    await nextTick();
    expect(chipNamed('Slow').getAttribute('aria-pressed')).toBe('true');
    expect(ratesOf(cardNamed('Alpha Model'))).toEqual({
      Input: '2', Output: '10', 'Cache read / write': '2 / 2',
    });
    expect(ratesOf(cardNamed('Legacy Model'))).toEqual({
      Input: '1', Output: '3', Thinking: '3', 'Per request': '0.25',
    });
  });

  it('filters cards to the selected group reachable models and keeps its multiplier', async () => {
    await mountPricing(GROUPED);
    expect(cards().map((card) => card.querySelector('.oa-pricing-card-name')?.textContent)).toEqual([
      'Public A', 'Tiered T', 'Image OpenAI',
    ]);
    expect(ratesOf(cardNamed('Image OpenAI'))[t('pricingPerImage')]).toBe('0.5');

    chipNamed('Slow').click();
    await nextTick();
    expect(cards().map((card) => card.querySelector('.oa-pricing-card-name')?.textContent)).toEqual([
      'Public A', 'Tiered T',
    ]);
    expect(cards().some((card) => card.textContent?.includes('Image OpenAI'))).toBe(false);
    expect(ratesOf(cardNamed('Public A')).Input).toBe('2');
    expect(rateGroups(cardNamed('Tiered T'))[0]?.rates.Input).toBe('5');

    // Search intersects with the selected group; clearing filters keeps the
    // group selection and its reachable cards.
    const search = host.querySelector<HTMLInputElement>('.oa-pricing-search input')!;
    search.value = 'image';
    search.dispatchEvent(new Event('input', { bubbles: true }));
    await nextTick();
    expect(cards()).toHaveLength(0);
    expect(host.textContent).toContain(t('pricingEmpty'));
    host.querySelector<HTMLButtonElement>('.oa-pricing-state .oa-pricing-btn')!.click();
    await nextTick();
    expect(search.value).toBe('');
    expect(cards().map((card) => card.querySelector('.oa-pricing-card-name')?.textContent)).toEqual([
      'Public A', 'Tiered T',
    ]);

    chipNamed('Default').click();
    await nextTick();
    expect(cards()).toHaveLength(3);
    expect(ratesOf(cardNamed('Image OpenAI'))[t('pricingPerImage')]).toBe('0.5');
  });

  it('shows the normal empty state without a clear button when only the group excludes every model', async () => {
    await mountPricing({
      ...SQUARE,
      models: SQUARE.models.map((model) => ({ ...model, group_names: ['Default'] })),
    });
    expect(cards()).toHaveLength(2);
    chipNamed('Slow').click();
    await nextTick();
    expect(cards()).toHaveLength(0);
    expect(host.textContent).toContain(t('pricingEmpty'));
    expect(host.textContent).not.toContain(t('pricingEmptyCatalogue'));
    expect(host.querySelector('.oa-pricing-state .oa-pricing-btn')).toBeNull();
    chipNamed('Default').click();
    await nextTick();
    expect(cards()).toHaveLength(2);
  });

  it('renders every resolved pricing tier and scales each bracket by the group multiplier', async () => {
    await mountPricing(TIERED);

    const card = cardNamed('Tiered Model');
    expect(card.textContent).toContain(t('pricingTiered'));
    expect(card.textContent).toContain(t('pricingTierFlat'));

    expect(rateGroups(card)).toEqual([
      {
        bound: `Input ≤200000`,
        rates: { Input: '10', Output: '20', 'Cache read / write': '10 / 10' },
        request: null,
      },
      {
        bound: `Input >200000`,
        rates: { Input: '2', Output: '4', 'Cache read / write': '2 / 2' },
        request: `${t('pricingRequest')}=0.5`,
      },
    ]);

    chipNamed('Slow').click();
    await nextTick();
    expect(rateGroups(card)).toEqual([
      {
        bound: `Input ≤200000`,
        rates: { Input: '5', Output: '10', 'Cache read / write': '5 / 5' },
        request: null,
      },
      {
        bound: `Input >200000`,
        rates: { Input: '1', Output: '2', 'Cache read / write': '1 / 1' },
        request: `${t('pricingRequest')}=0.25`,
      },
    ]);
  });

  it('explains progressive tier billing beside its brackets', async () => {
    await mountPricing({ ...TIERED, models: [{ ...TIERED.models[0]!, pricing: { ...TIERED.models[0]!.pricing, tier_mode: 'progressive' } }] });
    const card = cardNamed('Tiered Model');
    expect(card.textContent).toContain(t('pricingTiered'));
    expect(card.textContent).toContain(t('pricingTierProgressive'));
    expect(card.textContent).toContain(t('pricingTierProgressiveNote'));
    expect(rateGroups(card).map((group) => group.bound)).toEqual(['Input ≤200000', 'Input >200000']);
  });

  it('shows a distinct 1h cache rate and scopes the per-1M unit label to token rows', async () => {
    await mountPricing({
      ...SQUARE,
      models: [{
        ...SQUARE.models[0]!,
        pricing: {
          mode: 'per_million',
          per_million: {
            input_per_m: 4, output_per_m: 20, thinking_per_m: 20,
            cache_read_per_m: 2, cache_write_per_m: 4, cache_write_1h_per_m: 6, request_price: 0.5,
          },
        },
      }],
    });
    const card = cardNamed('Alpha Model');
    const block = card.querySelector<HTMLElement>('.oa-pricing-rates-block')!;
    expect(ratesOf(card)).toEqual({
      Input: '4', Output: '20', 'Cache read / write': `2 / 4 / 6 (${t('pricingCache1h')})`,
      'Per request': '0.5',
    });
    const order = [...block.children].map((node) => node.tagName + '.' + node.className);
    const tokenIndex = order.findIndex((value) => value.startsWith('DL.oa-pricing-rates'));
    const unitIndex = order.findIndex((value) => value.startsWith('P.oa-pricing-unit'));
    const requestIndex = order.findIndex((value) => value.includes('oa-pricing-request'));
    expect(tokenIndex).toBeGreaterThanOrEqual(0);
    expect(unitIndex).toBeGreaterThan(tokenIndex);
    expect(requestIndex).toBeGreaterThan(unitIndex);
    expect(block.querySelector('.oa-pricing-request .oa-pricing-unit')).toBeNull();
  });

  it('shows a per-image price separately from the chat request fee for image-capable models', async () => {
    await mountPricing({
      ...SQUARE,
      models: [{
        ...SQUARE.models[0]!,
        api_name: 'painter-model', display_name: 'Painter Model',
        supports_image_gen: true,
        endpoints: ['/v1/chat/completions', '/v1/messages', '/v1/responses', '/v1/images/generations'],
        pricing: {
          mode: 'per_million',
          image_request_price: 1.5,
          per_million: {
            input_per_m: 1, output_per_m: 2, thinking_per_m: 2,
            cache_read_per_m: 1, cache_write_per_m: 1, cache_write_1h_per_m: 1, request_price: 1.5,
          },
        },
      }],
    });
    const card = cardNamed('Painter Model');
    expect(card.textContent).toContain(t('pricingImages'));
    expect(imageRate(card)).toBe(`${t('pricingPerImage')}=1.5`);
    expect(ratesOf(card)[t('pricingPerImage')]).toBe('1.5');
    expect(ratesOf(card)[t('pricingRequest')]).toBe('1.5');
    expect(card.querySelectorAll('.oa-pricing-image')).toHaveLength(1);
  });

  it('de-emphasises protocol and metadata badges without touching the view-only marker', async () => {
    const base = SQUARE.models[0]!;
    await mountPricing({
      ...SQUARE,
      models: [{
        ...base,
        display_name: 'Layered Model',
        context_window: 64000,
        supports_image_gen: true,
        endpoints: ['/v1/chat/completions', '/v1/responses', '/v1/images/generations'],
        pricing: {
          ...base.pricing,
          tiered: true,
          tiers: [
            { up_to_tokens: 4096, input_price_per_m: 1, output_price_per_m: 2, request_price: 0, multiplier: 1 },
            { up_to_tokens: 0, input_price_per_m: 2, output_price_per_m: 4, request_price: 0, multiplier: 1 },
          ],
        },
      }],
    });
    const card = cardNamed('Layered Model');
    const badge = (label: string) => [...card.querySelectorAll('.oa-pricing-badge')].find((el) => el.textContent?.trim() === label)!;
    const contextBadge = [...card.querySelectorAll('.oa-pricing-badge')].find((el) => el.textContent?.includes(t('specContext')))!;

    expect(badge(t('pricingImages')).classList.contains('secondary')).toBe(false);
    expect(badge(t('pricingBadgeOpenAI')).classList.contains('secondary')).toBe(true);
    expect(badge(t('pricingBadgeResponses')).classList.contains('secondary')).toBe(true);
    expect(badge(`${t('pricingTiered')} · ${t('pricingTierFlat')}`).classList.contains('secondary')).toBe(true);
    expect(contextBadge.classList.contains('secondary')).toBe(true);
    expect(card.querySelectorAll('.oa-pricing-badge.muted')).toHaveLength(0);
  });

  it('keeps image pricing separate from every chat tier instead of sharing the first bracket', async () => {
    await mountPricing({
      ...SQUARE,
      models: [{
        ...SQUARE.models[0]!,
        api_name: 'painter-tiered', display_name: 'Painter Tiered',
        supports_image_gen: true,
        group_names: ['Double'],
        endpoints: ['/v1/chat/completions', '/v1/images/generations'],
        pricing: {
          mode: 'per_million', tiered: true, tier_mode: 'flat',
          image_request_price: 0.01,
          per_million: { input_per_m: 1, output_per_m: 2, thinking_per_m: 2, cache_read_per_m: 1, cache_write_per_m: 1, cache_write_1h_per_m: 1, request_price: 0.01 },
          tiers: [
            {
              up_to_tokens: 4096, input_price_per_m: 1, output_price_per_m: 2, thinking_price_per_m: 2,
              cache_read_price_per_m: 1, cache_write_per_m: 1, cache_write_1h_per_m: 1, request_price: 0.01, multiplier: 1,
            },
            {
              up_to_tokens: 0, input_price_per_m: 2, output_price_per_m: 4, thinking_price_per_m: 4,
              cache_read_price_per_m: 2, cache_write_per_m: 2, cache_write_1h_per_m: 2, request_price: 0.04, multiplier: 4,
            },
          ],
        },
      }],
      groups: [{ name: 'Double', billing_multiplier: 2 }],
      default_group: 'Double',
    });

    const card = cardNamed('Painter Tiered');
    expect(rateGroups(card)).toEqual([
      {
        bound: 'Input ≤4096',
        rates: { Input: '2', Output: '4', 'Cache read / write': '2 / 2' },
        request: `${t('pricingRequest')}=0.02`,
      },
      {
        bound: 'Input >4096',
        rates: { Input: '4', Output: '8', 'Cache read / write': '4 / 4' },
        request: `${t('pricingRequest')}=0.08`,
      },
    ]);
    expect(imageRate(card)).toBe(`${t('pricingPerImage')}=0.02`);
    expect(card.querySelectorAll('.oa-pricing-image')).toHaveLength(1);
    expect(card.querySelector('.oa-pricing-rates-block .oa-pricing-image')).toBeNull();
  });

  it('settles per-image prices at whole micros apart from raw chat request fees', async () => {
    const image = (
      name: string,
      pricing: PricingResponse['models'][number]['pricing'],
    ): PricingResponse['models'][number] => ({
      ...SQUARE.models[0]!,
      api_name: name.toLowerCase().replaceAll(' ', '-'), display_name: name,
      supports_image_gen: true,
      group_names: ['Double'],
      endpoints: ['/v1/chat/completions', '/v1/images/generations'],
      pricing,
    });
    const perMillion = (request: number, imageBase: number): PricingResponse['models'][number]['pricing'] => ({
      mode: 'per_million',
      image_request_price: imageBase,
      per_million: {
        input_per_m: 0, output_per_m: 0, thinking_per_m: 0,
        cache_read_per_m: 0, cache_write_per_m: 0, cache_write_1h_per_m: 0, request_price: request,
      },
    });
    const legacy = (request: number, imageBase: number): PricingResponse['models'][number]['pricing'] => ({
      mode: 'legacy',
      image_request_price: imageBase,
      legacy: { request, input_per_1k: 0, output_per_1k: 0, reasoning_per_1k: 0 },
    });
    const microsBase = (value: number): number => Math.round(value * 1_000_000) / 1_000_000;
    const tiny = 0.005 * 0.3335;
    await mountPricing({
      ...SQUARE,
      models: [
        image('Tiny multiplier', perMillion(tiny, microsBase(tiny))),
        image('Rounds to free', perMillion(0.0000004, microsBase(0.0000004))),
        image('Rounds to two', perMillion(0.0000006, microsBase(0.0000006))),
        image('Free image', perMillion(0, 0)),
        image('Legacy tiny', legacy(tiny, tiny)),
        image('Legacy single round', legacy(0.0000006, 0.0000006)),
      ],
      groups: [{ name: 'Double', billing_multiplier: 2 }],
      default_group: 'Double',
    });

    expect(ratesOf(cardNamed('Tiny multiplier'))[t('pricingPerImage')]).toBe('0.003336');
    expect(ratesOf(cardNamed('Tiny multiplier'))[t('pricingRequest')]).toBe('0.003335');
    expect(ratesOf(cardNamed('Rounds to free'))[t('pricingPerImage')]).toBe('0');
    expect(ratesOf(cardNamed('Rounds to free'))[t('pricingRequest')]).toBe('0.000001');
    expect(ratesOf(cardNamed('Rounds to two'))[t('pricingPerImage')]).toBe('0.000002');
    expect(ratesOf(cardNamed('Rounds to two'))[t('pricingRequest')]).toBe('0.000001');
    expect(ratesOf(cardNamed('Free image'))[t('pricingPerImage')]).toBe('0');
    expect(ratesOf(cardNamed('Free image'))[t('pricingRequest')]).toBeUndefined();
    expect(ratesOf(cardNamed('Legacy tiny'))[t('pricingPerImage')]).toBe('0.003335');
    expect(ratesOf(cardNamed('Legacy tiny'))[t('pricingRequest')]).toBe('0.003335');
    expect(ratesOf(cardNamed('Legacy single round'))[t('pricingPerImage')]).toBe('0.000001');
    expect(ratesOf(cardNamed('Legacy single round'))[t('pricingRequest')]).toBe('0.000001');
  });

  it('keeps an ordinary chat micro request fee raw and displays its scaled value', async () => {
    await mountPricing({
      ...SQUARE,
      models: [{
        ...SQUARE.models[0]!,
        api_name: 'micro-chat', display_name: 'Micro Chat',
        group_names: ['Double'],
        pricing: {
          mode: 'per_million',
          per_million: {
            input_per_m: 0, output_per_m: 0, thinking_per_m: 0,
            cache_read_per_m: 0, cache_write_per_m: 0, cache_write_1h_per_m: 0,
            request_price: 0.0000004,
          },
        },
      }],
      groups: [{ name: 'Double', billing_multiplier: 2 }],
      default_group: 'Double',
    });
    const card = cardNamed('Micro Chat');
    expect(imageRate(card)).toBeNull();
    expect(ratesOf(card)[t('pricingRequest')]).toBe('0.000001');
  });

  it('does not show an image price without a valid image endpoint', async () => {
    await mountPricing({
      ...SQUARE,
      models: [
        {
          ...SQUARE.models[0]!,
          api_name: 'chat-only-image-flag', display_name: 'Chat Only Flag',
          supports_image_gen: true,
          endpoints: ['/v1/chat/completions', '/v1/messages', '/v1/responses'],
          pricing: {
            mode: 'per_million',
            image_request_price: 0.5,
            per_million: {
              input_per_m: 4, output_per_m: 20, thinking_per_m: 20,
              cache_read_per_m: 4, cache_write_per_m: 4, cache_write_1h_per_m: 4, request_price: 0.5,
            },
          },
        },
        {
          ...SQUARE.models[0]!,
          api_name: 'image-endpoint-no-base', display_name: 'Image Endpoint No Base',
          supports_image_gen: true,
          endpoints: ['/v1/chat/completions', '/v1/images/generations'],
          pricing: {
            mode: 'per_million',
            per_million: {
              input_per_m: 4, output_per_m: 20, thinking_per_m: 20,
              cache_read_per_m: 4, cache_write_per_m: 4, cache_write_1h_per_m: 4, request_price: 0.25,
            },
          },
        },
      ],
    });
    for (const name of ['Chat Only Flag', 'Image Endpoint No Base']) {
      const card = cardNamed(name);
      expect(imageRate(card)).toBeNull();
      expect(ratesOf(card)[t('pricingPerImage')]).toBeUndefined();
      expect(card.querySelectorAll('.oa-pricing-image')).toHaveLength(0);
    }
    expect(ratesOf(cardNamed('Chat Only Flag'))[t('pricingRequest')]).toBe('0.5');
    expect(ratesOf(cardNamed('Image Endpoint No Base'))[t('pricingRequest')]).toBe('0.25');
  });

  it('shows audio badges from real endpoints, keeps valid image endpoints, and omits chat endpoints', async () => {
    await mountPricing(AUDIO);

    const tts = cardNamed('Voice TTS');
    expect(badgesOf(tts)).toContain(t('pricingSpeech'));
    expect(badgesOf(tts)).not.toContain(t('pricingTranscription'));
    expect(badgesOf(tts)).not.toContain(t('pricingBadgeOpenAI'));
    expect(badgesOf(tts)).not.toContain(t('pricingBadgeResponses'));
    expect(badgesOf(tts)).not.toContain(t('pricingBadgeAnthropic'));

    const asr = cardNamed('Voice ASR');
    expect(badgesOf(asr)).toContain(t('pricingTranscription'));
    expect(badgesOf(asr)).not.toContain(t('pricingSpeech'));
    expect(badgesOf(asr)).not.toContain(t('pricingBadgeOpenAI'));

    const both = cardNamed('Voice Both');
    expect(badgesOf(both)).toContain(t('pricingSpeech'));
    expect(badgesOf(both)).toContain(t('pricingTranscription'));
    expect(badgesOf(both)).not.toContain(t('pricingBadgeOpenAI'));

    const hybrid = cardNamed('Voice Image');
    expect(badgesOf(hybrid)).toContain(t('pricingSpeech'));
    expect(badgesOf(hybrid)).toContain(t('pricingImages'));
    expect(badgesOf(hybrid)).not.toContain(t('pricingBadgeOpenAI'));
    expect(badgesOf(hybrid)).not.toContain(t('pricingBadgeAnthropic'));

    const chat = cardNamed('Chat Stays');
    expect(badgesOf(chat)).toContain(t('pricingBadgeOpenAI'));
    expect(badgesOf(chat)).toContain(t('pricingBadgeAnthropic'));
    expect(badgesOf(chat)).not.toContain(t('pricingSpeech'));
    expect(badgesOf(chat)).not.toContain(t('pricingTranscription'));
  });

  it('shows one settled per-request audio price without token rates or per-million units', async () => {
    await mountPricing(AUDIO);

    const tts = cardNamed('Voice TTS');
    expect(audioRate(tts)).toBe(`${t('pricingRequest')}=0.003336`);
    expect(ratesOf(tts)).toEqual({ [t('pricingRequest')]: '0.003336' });
    expect(tts.querySelector('.oa-pricing-unit')).toBeNull();
    expect(tts.querySelectorAll('.oa-pricing-rates-block')).toHaveLength(0);
    expect(badgesOf(tts)).not.toContain(t('pricingTiered'));
    expect(tts.textContent).not.toContain(t('pricingPerM'));

    const asr = cardNamed('Voice ASR');
    expect(audioRate(asr)).toBe(`${t('pricingRequest')}=0.003335`);
    expect(ratesOf(asr)).toEqual({ [t('pricingRequest')]: '0.003335' });
    expect(asr.querySelector('.oa-pricing-unit')).toBeNull();

    const both = cardNamed('Voice Both');
    expect(audioRate(both)).toBe(`${t('pricingRequest')}=0`);
    expect(ratesOf(both)).toEqual({ [t('pricingRequest')]: '0' });
    expect(both.querySelector('.oa-pricing-unit')).toBeNull();

    const hybrid = cardNamed('Voice Image');
    expect(imageRate(hybrid)).toBe(`${t('pricingPerImage')}=1`);
    expect(audioRate(hybrid)).toBe(`${t('pricingRequest')}=1`);
    expect(hybrid.querySelector('.oa-pricing-unit')).toBeNull();
    expect(hybrid.querySelectorAll('.oa-pricing-rates-block')).toHaveLength(0);

    // Ordinary chat rows keep their token rows and per-million label.
    const chat = cardNamed('Chat Stays');
    expect(ratesOf(chat).Input).toBe('8');
    expect(chat.querySelector('.oa-pricing-unit')).not.toBeNull();
  });

  it('offers audio filters only for the audio endpoints present in the catalogue', async () => {
    await mountPricing(AUDIO);

    const speechChip = chipNamed(t('pricingSpeech'));
    const transcriptionChip = chipNamed(t('pricingTranscription'));
    speechChip.click();
    await nextTick();
    expect(cards().map((card) => card.querySelector('.oa-pricing-card-name')?.textContent)).toEqual([
      'Voice TTS', 'Voice Both', 'Voice Image',
    ]);
    speechChip.click();
    await nextTick();
    expect(cards()).toHaveLength(5);

    transcriptionChip.click();
    await nextTick();
    expect(cards().map((card) => card.querySelector('.oa-pricing-card-name')?.textContent)).toEqual([
      'Voice ASR', 'Voice Both',
    ]);
  });

  it('omits audio filters when the catalogue has no audio endpoints', async () => {
    await mountPricing();
    expect(() => chipNamed(t('pricingSpeech'))).toThrow();
    expect(() => chipNamed(t('pricingTranscription'))).toThrow();
    expect(host.querySelectorAll('.oa-pricing-chips').item(1)?.querySelectorAll('.oa-pricing-chip')).toHaveLength(4);
  });

  it('shows only the audio filter whose endpoint is present', async () => {
    await mountPricing({
      ...SQUARE,
      models: [{
        ...SQUARE.models[0]!,
        endpoints: ['/v1/audio/speech'],
        pricing: { ...SQUARE.models[0]!.pricing, audio_request_price: 0 },
      }],
    });
    expect(chipNamed(t('pricingSpeech'))).toBeTruthy();
    expect(() => chipNamed(t('pricingTranscription'))).toThrow();
  });

  it('translates audio badges and filters in both interface languages', async () => {
    await mountPricing(AUDIO);
    expect(cardNamed('Voice TTS').textContent).toContain('Speech');
    expect(chipNamed('Speech')).toBeTruthy();
    await changeLanguage('zh');
    await nextTick();
    expect(cardNamed('Voice TTS').textContent).toContain('语音合成');
    expect(cardNamed('Voice ASR').textContent).toContain('语音转文字');
    expect(chipNamed('语音合成')).toBeTruthy();
    expect(chipNamed('语音转文字')).toBeTruthy();
    await changeLanguage('en');
  });

  it('gives view-only rows no copyable id or button and keeps duplicate display names distinct', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    const twinOne = {
      ...withoutApiName(SQUARE.models[1]!),
      display_name: 'Alpha Model',
      description: 'A view-only twin',
      usable: false,
    };
    const twinTwo = {
      ...withoutApiName(SQUARE.models[1]!),
      display_name: 'Alpha Model',
      description: 'Another view-only twin',
      usable: false,
    };
    await mountPricing({
      ...SQUARE,
      models: [SQUARE.models[0]!, twinOne, twinTwo],
    });
    expect(cards()).toHaveLength(3);
    const viewOnly = cards().filter((card) => card.querySelector('.oa-pricing-badge.muted'));
    expect(viewOnly).toHaveLength(2);
    expect(viewOnly.map((card) => card.textContent)).toEqual([
      expect.stringContaining('A view-only twin'),
      expect.stringContaining('Another view-only twin'),
    ]);
    for (const card of viewOnly) {
      expect(card.querySelector('.oa-pricing-id')).toBeNull();
      expect(card.querySelector('.oa-pricing-copy')).toBeNull();
    }
    expect(cardNamed('Alpha Model').querySelector('.oa-pricing-copy')).not.toBeNull();
    expect(host.querySelectorAll('.oa-pricing-copy')).toHaveLength(1);
    expect(warn.mock.calls.flat().join(' ')).not.toContain('Duplicate keys');

    // Searching the literal word "undefined" must not match rows whose
    // api_name the wire omitted.
    const search = host.querySelector<HTMLInputElement>('.oa-pricing-search input')!;
    search.value = 'undefined';
    search.dispatchEvent(new Event('input', { bubbles: true }));
    await nextTick();
    expect(cards()).toHaveLength(0);
    expect(host.textContent).toContain(t('pricingEmpty'));
  });

  it('uses neutral empty copy when the catalogue itself is empty', async () => {
    stubPricing(200, { models: [], groups: [{ name: 'Default', billing_multiplier: 1 }], default_group: 'Default' });
    await mount();
    await vi.waitFor(() => expect(host.textContent).toContain(t('pricingEmptyCatalogue')));
    expect(host.textContent).not.toContain(t('pricingEmpty'));
    expect(host.querySelector('.oa-pricing-state .oa-pricing-btn')).toBeNull();
  });

  it('filters by search and capability chips together and offers to clear filters', async () => {
    await mountPricing();

    chipNamed(t('pricingReasoning')).click();
    await nextTick();
    expect(cards()).toHaveLength(1);
    expect(host.querySelector('.oa-pricing-card-name')?.textContent).toBe('Alpha Model');

    chipNamed(t('pricingReasoning')).click();
    const search = host.querySelector<HTMLInputElement>('.oa-pricing-search input')!;
    search.value = 'old weights';
    search.dispatchEvent(new Event('input', { bubbles: true }));
    await nextTick();
    expect(cards()).toHaveLength(1);
    expect(host.querySelector('.oa-pricing-card-name')?.textContent).toBe('Legacy Model');

    search.value = 'nothing matches';
    search.dispatchEvent(new Event('input', { bubbles: true }));
    await nextTick();
    expect(host.textContent).toContain(t('pricingEmpty'));
    const clear = host.querySelector<HTMLButtonElement>('.oa-pricing-state .oa-pricing-btn')!;
    expect(clear.textContent?.trim()).toBe(t('pricingClearFilters'));
    clear.click();
    await nextTick();
    expect(cards()).toHaveLength(2);
    expect(search.value).toBe('');
  });

  it('labels the chip rows for assistive technology and notes the credit unit', async () => {
    await mountPricing();

    const labels = [...host.querySelectorAll('[role="group"]')].map((node) => node.getAttribute('aria-label'));
    expect(labels).toContain(t('pricingGroupsLabel'));
    expect(labels).toContain(t('pricingCapabilitiesLabel'));
    expect(host.textContent).toContain(t('pricingCreditsNote'));
  });

  it('copies the advertised model id and reports it inline', async () => {
    await mountPricing();

    const copy = cardNamed('Alpha Model').querySelector<HTMLButtonElement>('.oa-pricing-copy')!;
    expect(copy.textContent).toContain(t('copy'));
    copy.click();
    await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith('alpha-model'));
    await vi.waitFor(() => expect(copy.textContent).toContain(t('copied')));
  });

  it('reports a failed clipboard write instead of staying silent', async () => {
    writeText.mockRejectedValueOnce(new Error('denied'));
    await mountPricing();

    const copy = cardNamed('Alpha Model').querySelector<HTMLButtonElement>('.oa-pricing-copy')!;
    copy.click();
    await vi.waitFor(() => expect(cardNamed('Alpha Model').textContent).toContain(t('copyFailed')));
  });

  it('shows the signed-in group first and keeps its multiplier selected', async () => {
    adopt(makeAccount({ username: 'ada', nickname: 'Ada' }));
    await mountPricing({ ...SQUARE, current_group: { name: 'Slow', billing_multiplier: 0.5 } });

    expect(chipNamed('Slow').getAttribute('aria-pressed')).toBe('true');
    expect(host.textContent).toContain(`${t('pricingYourGroup')}: Slow (0.5x)`);
    expect(host.textContent).toContain(t('backToChat'));
    expect(ratesOf(cardNamed('Alpha Model')).Input).toBe('2');
    // Slow was already in the published list, so it must not be duplicated.
    expect(host.querySelectorAll('.oa-pricing-chips').item(0)?.querySelectorAll('.oa-pricing-chip')).toHaveLength(2);
  });

  it('merges a signed-in group missing from the published list so its chip and multiplier apply', async () => {
    adopt(makeAccount({ username: 'ada', nickname: 'Ada' }));
    await mountPricing({
      ...SQUARE,
      models: SQUARE.models.map((model) => ({ ...model, group_names: ['Default', 'Slow', 'Staff'] })),
      groups: [{ name: 'Default', billing_multiplier: 1 }],
      current_group: { name: 'Staff', billing_multiplier: 0.25 },
    });

    expect(chipNamed('Staff').getAttribute('aria-pressed')).toBe('true');
    expect(chipNamed('Staff').textContent).toContain('0.25x');
    expect(host.querySelectorAll('.oa-pricing-chips').item(0)?.querySelectorAll('.oa-pricing-chip')).toHaveLength(2);
    expect(host.textContent).toContain(`${t('pricingYourGroup')}: Staff (0.25x)`);
    expect(ratesOf(cardNamed('Alpha Model')).Input).toBe('1');
  });

  it('shows every card for an administrator whose own group was appended to each model', async () => {
    adopt(makeAccount({ username: 'ada', nickname: 'Ada' }));
    const adminSquare: PricingResponse = {
      ...GROUPED,
      current_group: { name: 'Staff', billing_multiplier: 0.25 },
      models: GROUPED.models.map((model) => ({
        ...model,
        group_names: model.api_name === 'img-openai' ? ['Default', 'Staff'] : ['Default', 'Slow', 'Staff'],
      })),
    };
    await mountPricing(adminSquare);

    expect(chipNamed('Staff').getAttribute('aria-pressed')).toBe('true');
    expect(cards()).toHaveLength(3);
    expect(ratesOf(cardNamed('Public A')).Input).toBe('1');
    expect(ratesOf(cardNamed('Image OpenAI'))[t('pricingPerImage')]).toBe('0.125');
    chipNamed('Slow').click();
    await nextTick();
    expect(cards().map((card) => card.querySelector('.oa-pricing-card-name')?.textContent)).toEqual([
      'Public A', 'Tiered T',
    ]);
  });

  it('falls back to the default group and hides the note when the current group has no name', async () => {
    adopt(makeAccount({ username: 'ada', nickname: 'Ada' }));
    await mountPricing({
      ...SQUARE,
      current_group: { name: '', billing_multiplier: 0.5 },
    });

    expect(chipNamed('Default').getAttribute('aria-pressed')).toBe('true');
    expect(host.textContent).not.toContain(t('pricingYourGroup'));
    expect(ratesOf(cardNamed('Alpha Model')).Input).toBe('4');
  });

  it('does not act on a late error response after the reader navigated away', async () => {
    adopt(makeAccount({ username: 'ada', nickname: 'Ada' }));
    let resolveFetch: (response: Response) => void = () => {};
    const fetchMock = vi.fn((_input: RequestInfo | URL, _init?: RequestInit) => new Promise<Response>((resolve) => {
      resolveFetch = resolve;
    }));
    vi.stubGlobal('fetch', fetchMock);
    await mount();
    await router.push('/');
    await nextTick();
    expect(router.currentRoute.value.path).toBe('/');
    const signal = fetchMock.mock.calls[0]?.[1]?.signal;
    expect(signal?.aborted).toBe(true);

    resolveFetch(new Response(JSON.stringify({ error: { code: 'pricing_login_required', message: 'Sign in.' } }), {
      status: 403,
      headers: { 'Content-Type': 'application/json' },
    }));
    await new Promise((resolve) => setTimeout(resolve, 0));
    await nextTick();
    expect(router.currentRoute.value.path).toBe('/');
    expect(currentUser.value).not.toBeNull();
  });

  it('sends a refused anonymous visitor to sign in with the page as next', async () => {
    stubPricing(403, { error: { code: 'pricing_login_required', message: 'Sign in to view pricing.' } });
    await mount();
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/login'));
    expect(router.currentRoute.value.query['next']).toBe('/pricing');
  });

  it('drops a stale local session before sending a refused signed-in visitor to sign in', async () => {
    adopt(makeAccount({ username: 'ada', nickname: 'Ada' }));
    stubPricing(403, { error: { code: 'pricing_login_required', message: 'Sign in to view pricing.' } });
    await mount();
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/login'));
    expect(router.currentRoute.value.query['next']).toBe('/pricing');
    expect(host.querySelector('.oa-pricing')).toBeNull();
  });

  it('surfaces an error instead of an empty catalogue when leaving is aborted', async () => {
    stubPricing(404, { error: { code: 'pricing_disabled', message: 'The model square is not available.' } });
    let blocked = false;
    await mount('/pricing', [
      { path: '/pricing', component: PricingView },
      { path: '/login', component: { render: () => null } },
      { path: '/', component: { render: () => null } },
    ], (to) => {
      if (to.path === '/' && !blocked) {
        blocked = true;
        return false;
      }
    });
    await vi.waitFor(() => expect(host.querySelector('[role="alert"]')).not.toBeNull());
    expect(host.textContent).toContain(t('pricingLoadFailed'));
  });

  it('sends a visitor away when the square has been disabled', async () => {
    stubPricing(404, { error: { code: 'pricing_disabled', message: 'The model square is not available.' } });
    await mount('/pricing', [
      { path: '/pricing', component: PricingView },
      { path: '/login', component: { render: () => null } },
      { path: '/', component: { render: () => null } },
    ]);
    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/'));
  });
});
