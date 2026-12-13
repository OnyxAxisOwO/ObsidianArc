import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createApp, h, ref, type App } from 'vue';
import { api } from '@/api/client';
import { providePanelHost } from '@/composables/usePanelHost';
import { changeLanguage, t } from '@/composables/useI18n';
import UsagePanel from '@/views/UsagePanel.vue';
import { settle } from './helpers';

vi.mock('@/api/client', () => ({
  ApiError: class ApiError extends Error {
    readonly status: number;
    readonly code: string;
    constructor(status: number, code: string, message: string) {
      super(message);
      this.name = 'ApiError';
      this.status = status;
      this.code = code;
    }
  },
  api: {
    get: vi.fn() as unknown as <T>(url: string) => Promise<T>,
    post: vi.fn() as unknown as <T>(url: string, body?: unknown) => Promise<T>,
  },
}));

vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }));

const get = vi.mocked(api.get);
let app: App | null = null;
let host: HTMLElement;
let panelHost: HTMLElement;

beforeEach(async () => {
  await changeLanguage('en');
  localStorage.clear();
  host = document.createElement('div');
  panelHost = document.createElement('div');
  document.body.append(host, panelHost);
});

afterEach(() => {
  app?.unmount();
  app = null;
  host.remove();
  panelHost.remove();
  vi.clearAllMocks();
});

describe('UsagePanel wallet ledger and cache/billing transparency', () => {
  it('shows 0-balance wallet in quota_then_wallet mode, loads /api/wallet/ledger, and renders cache/cost/source', async () => {
    const requestedUrls: string[] = [];
    get.mockImplementation(async (url: string) => {
      requestedUrls.push(url);
      if (url === '/api/usage/me') {
        return {
          unlimited: false,
          billing_mode: 'quota_then_wallet',
          billing_multiplier: 1,
          wallet: {
            balance_micros: 0,
            reserved_micros: 0,
            available_micros: 0,
            balance: 0,
            available: 0,
          },
          windows: [],
        };
      }
      if (url.startsWith('/api/wallet/ledger?')) {
        return {
          entries: [
            {
              id: 'wl-1',
              delta_micros: 10_000_000,
              delta: 10,
              balance_after: 10_000_000,
              balance: 10,
              kind: 'topup',
              note: 'Stripe #01',
              created_at: Date.now() - 60_000,
            },
            {
              id: 'wl-2',
              delta_micros: -10_000_000,
              delta: -10,
              balance_after: 0,
              balance: 0,
              kind: 'usage',
              created_at: Date.now() - 10_000,
            },
          ],
          total: 2,
        };
      }
      if (url.startsWith('/api/usage/me/history?')) {
        return {
          totals: {
            requests: 1,
            input_tokens: 1000,
            output_tokens: 200,
            reasoning_tokens: 0,
            cache_read_tokens: 800,
            cache_creation_tokens: 150,
            total_tokens: 1200,
            credits: 0.0042,
            cost_micros: 4200,
            errors: 0,
          },
          turns: [
            {
              id: 't1',
              model_name: 'Claude 4.5',
              input_tokens: 1000,
              output_tokens: 200,
              reasoning_tokens: 0,
              cache_read_tokens: 800,
              cache_creation_tokens: 150,
              total_tokens: 1200,
              credits: 0.0042,
              cost_micros: 4200,
              billing_source: 'wallet',
              status: 'ok',
              started_at: Date.now() - 5_000,
              finished_at: Date.now() - 4_000,
            },
          ],
        };
      }
      if (url === '/api/usage/cards') return { cards: [] };
      if (url === '/api/bonus') return { bars: [] };
      if (url === '/api/checkin') return { enabled: false };
      throw new Error(`unexpected ${url}`);
    });

    app = createApp({
      setup() {
        providePanelHost(ref(panelHost));
      },
      render: () => h(UsagePanel),
    });
    app.mount(host);
    await settle();

    expect(requestedUrls.some((u) => u.startsWith('/api/wallet/ledger?'))).toBe(true);

    const text = panelHost.textContent ?? '';
    // Wallet balance visible at 0.0000 in quota_then_wallet mode
    expect(text).toContain(`${t('walletBalance')}: 0.0000`);
    // Wallet ledger entries rendered
    expect(text).toContain(t('secWalletLedger'));
    expect(text).toContain('Stripe #01');
    expect(text).toContain('+10.0000');
    expect(text).toContain('-10.0000');
    // Cache hits, micro-cost (4 decimals), and billing source rendered on recent turn & totals
    expect(text).toContain('800 / +150');
    expect(text).toContain('0.0042');
    expect(text).toContain(t('billingSourceWallet'));
    expect(text).toContain('800 cached');
  });

  it('displays 6-decimal micro-costs below 0.0001 and keeps wallet visible when historical spend exists in quota_only mode', async () => {
    get.mockImplementation(async (url: string) => {
      if (url === '/api/usage/me') {
        return {
          unlimited: false,
          billing_mode: 'quota_only',
          wallet: {
            balance_micros: 0,
            reserved_micros: 0,
            available_micros: 0,
            total_recharged: 1_000_000,
            total_spent: 1_000_000,
            balance: 0,
            available: 0,
          },
          windows: [],
        };
      }
      if (url.startsWith('/api/wallet/ledger?')) {
        return {
          entries: [
            {
              id: 'wl-tiny',
              delta_micros: -15,
              delta: -0.000015,
              balance_after: 0,
              balance: 0,
              kind: 'usage',
              created_at: Date.now() - 5_000,
            },
          ],
          total: 1,
        };
      }
      if (url.startsWith('/api/usage/me/history?')) {
        return {
          totals: {
            requests: 1,
            input_tokens: 100,
            output_tokens: 20,
            reasoning_tokens: 0,
            total_tokens: 120,
            credits: 0.000015,
            cost_micros: 15,
            errors: 0,
          },
          turns: [
            {
              id: 't-tiny',
              model_name: 'Mini',
              input_tokens: 100,
              output_tokens: 20,
              reasoning_tokens: 0,
              total_tokens: 120,
              credits: 0.000015,
              cost_micros: 15,
              billing_source: 'wallet',
              status: 'ok',
              started_at: Date.now() - 5_000,
              finished_at: Date.now() - 4_000,
            },
          ],
        };
      }
      if (url === '/api/usage/cards') return { cards: [] };
      if (url === '/api/bonus') return { bars: [] };
      if (url === '/api/checkin') return { enabled: false };
      throw new Error(`unexpected ${url}`);
    });

    app = createApp({
      setup() {
        providePanelHost(ref(panelHost));
      },
      render: () => h(UsagePanel),
    });
    app.mount(host);
    await settle();

    const text = panelHost.textContent ?? '';
    expect(text).toContain(t('secWalletLedger'));
    expect(text).toContain('-0.000015');
    expect(text).toContain('0.000015');
  });
});
