import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createApp, h, nextTick, type App } from 'vue';
import { createMemoryHistory, createRouter, RouterView, type Router } from 'vue-router';
import { changeLanguage, t } from '../src/composables/useI18n';
import PricingView from '../src/views/PricingView.vue';
import { adopt, forget, site, siteInfo } from '../src/stores/session';
import type { PricingResponse } from '../src/lib/pricing';
import { makeAccount } from './fixtures/account';

const { writeText } = vi.hoisted(() => ({ writeText: vi.fn(async () => undefined) }));

const SQUARE: PricingResponse = {
  models: [
    {
      api_name: 'alpha-model', display_name: 'Alpha Model', description: 'Reasons well', avatar: '', usable: true,
      supports_reasoning: true, supports_images: false, supports_vision: false, supports_tools: true,
      supports_image_gen: false, supports_chat_image_gen: false, context_window: 128000, max_output_tokens: 4096,
      endpoints: ['/v1/chat/completions', '/v1/messages', '/v1/responses'],
      pricing: {
        mode: 'per_million', tiered: true, tier_mode: 'flat',
        per_million: { input_per_m: 4, output_per_m: 20, thinking_per_m: 20, cache_read_per_m: 4, cache_write_per_m: 4, cache_write_1h_per_m: 4, request_price: 0 },
      },
    },
    {
      api_name: 'legacy-model', display_name: 'Legacy Model', description: 'Old weights', avatar: '', usable: true,
      supports_reasoning: false, supports_images: false, supports_vision: false, supports_tools: false,
      supports_image_gen: false, supports_chat_image_gen: false, context_window: 32000, max_output_tokens: 2048,
      endpoints: ['/v1/chat/completions'],
      pricing: { mode: 'legacy', legacy: { request: 0.5, input_per_1k: 0.002, output_per_1k: 0.006, reasoning_per_1k: 0.006 } },
    },
  ],
  groups: [{ name: 'Default', billing_multiplier: 1 }, { name: 'Slow', billing_multiplier: 0.5 }],
  default_group: 'Default',
};

let app: App | undefined;
let host: HTMLElement;
let router: Router;

beforeEach(async () => {
  await changeLanguage('en');
  host = document.createElement('div');
  document.body.append(host);
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  writeText.mockClear();
  site.value = { ...siteInfo.value, pricing_enabled: true, pricing_public: true };
});

afterEach(() => {
  app?.unmount();
  app = undefined;
  site.value = null;
  forget();
  vi.unstubAllGlobals();
});

function stubPricing(status = 200, body: unknown = SQUARE): void {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })));
}

async function mount(): Promise<void> {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/pricing', component: PricingView },
      { path: '/login', component: { render: () => null } },
      { path: '/', component: { render: () => null } },
    ],
  });
  await router.push('/pricing');
  await router.isReady();
  app = createApp({ render: () => h(RouterView) });
  app.use(router);
  app.mount(host);
  await vi.waitFor(() => expect(host.querySelector('.oa-pricing-card')).not.toBeNull());
}

function cardNamed(name: string): HTMLElement {
  const found = [...host.querySelectorAll<HTMLElement>('.oa-pricing-card')]
    .find((card) => card.querySelector('.oa-pricing-card-name')?.textContent?.trim() === name);
  if (!found) throw new Error(`card not found: ${name}`);
  return found;
}

function ratesOf(card: HTMLElement): Record<string, string> {
  const out: Record<string, string> = {};
  for (const row of card.querySelectorAll('.oa-pricing-rate')) {
    out[row.querySelector('dt')?.textContent?.trim() ?? ''] = row.querySelector('dd')?.textContent?.trim() ?? '';
  }
  return out;
}

function chipNamed(text: string): HTMLButtonElement {
  const found = [...host.querySelectorAll<HTMLButtonElement>('.oa-pricing-chip')]
    .find((chip) => chip.textContent?.trim().startsWith(text));
  if (!found) throw new Error(`chip not found: ${text}`);
  return found;
}

describe('the model square page', () => {
  it('draws both pricing modes and scales prices when another group chip is selected', async () => {
    stubPricing();
    await mount();

    expect(ratesOf(cardNamed('Alpha Model'))).toEqual({
      Input: '4', Output: '20', 'Cache read / write': '4 / 4',
    });
    expect(cardNamed('Alpha Model').textContent).toContain(t('pricingTiered'));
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

  it('filters by search and capability chips together', async () => {
    stubPricing();
    await mount();

    chipNamed(t('pricingReasoning')).click();
    await nextTick();
    expect(host.querySelectorAll('.oa-pricing-card')).toHaveLength(1);
    expect(host.querySelector('.oa-pricing-card-name')?.textContent).toBe('Alpha Model');

    chipNamed(t('pricingReasoning')).click();
    const search = host.querySelector<HTMLInputElement>('.oa-pricing-search input')!;
    search.value = 'old weights';
    search.dispatchEvent(new Event('input', { bubbles: true }));
    await nextTick();
    expect(host.querySelectorAll('.oa-pricing-card')).toHaveLength(1);
    expect(host.querySelector('.oa-pricing-card-name')?.textContent).toBe('Legacy Model');

    search.value = 'nothing matches';
    search.dispatchEvent(new Event('input', { bubbles: true }));
    await nextTick();
    expect(host.textContent).toContain(t('pricingEmpty'));
  });

  it('copies the advertised model id and reports it inline', async () => {
    stubPricing();
    await mount();

    const copy = cardNamed('Alpha Model').querySelector<HTMLButtonElement>('.oa-pricing-copy')!;
    expect(copy.textContent).toContain(t('copy'));
    copy.click();
    await vi.waitFor(() => expect(writeText).toHaveBeenCalledWith('alpha-model'));
    await vi.waitFor(() => expect(copy.textContent).toContain(t('copied')));
  });

  it('shows the signed-in group first and keeps its multiplier selected', async () => {
    stubPricing(200, { ...SQUARE, current_group: { name: 'Slow', billing_multiplier: 0.5 } });
    adopt(makeAccount({ username: 'ada', nickname: 'Ada' }));
    await mount();

    expect(chipNamed('Slow').getAttribute('aria-pressed')).toBe('true');
    expect(host.textContent).toContain(`${t('pricingYourGroup')}: Slow (0.5x)`);
    expect(host.textContent).toContain(t('backToChat'));
    expect(ratesOf(cardNamed('Alpha Model')).Input).toBe('2');
  });

  it('sends a refused anonymous visitor to sign in with the page as next', async () => {
    stubPricing(403, { error: { code: 'pricing_login_required', message: 'Sign in to view pricing.' } });
    router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/pricing', component: PricingView },
        { path: '/login', component: { render: () => null } },
      ],
    });
    await router.push('/pricing');
    await router.isReady();
    app = createApp({ render: () => h(RouterView) });
    app.use(router);
    app.mount(host);

    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/login'));
    expect(router.currentRoute.value.query['next']).toBe('/pricing');
  });

  it('sends a visitor away when the square has been disabled', async () => {
    stubPricing(404, { error: { code: 'pricing_disabled', message: 'The model square is not available.' } });
    router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/pricing', component: PricingView },
        { path: '/login', component: { render: () => null } },
        { path: '/', component: { render: () => null } },
      ],
    });
    await router.push('/pricing');
    await router.isReady();
    app = createApp({ render: () => h(RouterView) });
    app.use(router);
    app.mount(host);

    await vi.waitFor(() => expect(router.currentRoute.value.path).toBe('/'));
  });
});
