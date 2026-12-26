import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { createApp, defineComponent, h, nextTick, reactive, ref, type App } from 'vue';
import { createMemoryHistory, createRouter } from 'vue-router';
import AdminModelEditor from '../src/views/admin/AdminModelEditor.vue';
import { provideAdminView } from '../src/views/admin/adminView';
import { providePanelHost } from '../src/composables/usePanelHost';
import { blankModelForm, modelPayload } from '../src/views/admin/modelForm';
import type { DetectedModel } from '../src/views/admin/AdminDetectModels.vue';
import ModelInfo from '../src/chat/ModelInfo.vue';
import type { AvailableModel } from '../src/chat/useModels';
import FrontPage from '../src/views/FrontPage.vue';
import LandingView from '../src/views/LandingView.vue';
import AuthView from '../src/views/AuthView.vue';
import AboutPanel from '../src/views/AboutPanel.vue';
import { installPlugins, pluginDisclosures } from '../src/plugins/registry';
import commercePlugin from '../src/plugins/commerce/commerce.plugin';
import moderationPlugin from '../src/plugins/moderation/moderation.plugin';

let app: App | undefined;
let host: HTMLElement;

beforeEach(() => {
  host = document.createElement('div');
  document.body.append(host);
});

afterEach(() => {
  app?.unmount();
  app = undefined;
  host.remove();
  installPlugins([], {});
});

describe('AdminModelEditor pricing tiers', () => {
  it('adds tiers with inherit defaults and normalizes cleared tier rates to -1', async () => {
    const form = reactive(blankModelForm());
    form.pricingMode = 'per_million';
    form.inputPricePerM = 2.5;
    form.outputPricePerM = 10;
    const detected = ref<DetectedModel[]>([]);

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/:pathMatch(.*)*', component: { render: () => null } }],
    });
    await router.push('/');
    await router.isReady();

    const Wrapper = defineComponent({
      setup() {
        providePanelHost(ref<HTMLElement | null>(host));
        provideAdminView({
          setTitle() {},
          reload() {},
          params: [],
          actionsHost: document.createElement('div'),
        });
        return () => h(AdminModelEditor, {
          form,
          'onUpdate:form': (next) => Object.assign(form, next),
          detected: detected.value,
          'onUpdate:detected': (next) => { detected.value = next; },
          existing: null,
          many: false,
          providers: [{ id: 'p1', name: 'OpenAI', kind: 'openai', enabled: true }],
          groups: [],
          models: [],
          meta: { reasoning_styles: [], default_reasoning_tiers: [], roles: [], provider_kinds: [], windows: [], admin_permissions: [] } as never,
          status: undefined,
          users: null,
          busy: false,
          error: '',
          idCopied: false,
        });
      },
    });

    app = createApp(Wrapper);
    app.use(router);
    app.mount(host);
    await nextTick();

    const weightsCard = host.querySelector('#secWeights');
    expect(weightsCard).toBeTruthy();
    const addBtn = [...weightsCard!.querySelectorAll('button')].find((b) => b.textContent?.includes('Add tier') || b.textContent?.includes('添加阶梯'));
    expect(addBtn).toBeTruthy();
    addBtn!.click();
    await nextTick();

    expect(form.pricingTiers).toHaveLength(1);
    expect(form.pricingTiers[0]).toMatchObject({
      up_to_tokens: 200000,
      input_price_per_m: 2.5,
      output_price_per_m: 10,
      thinking_price_per_m: -1,
      cache_read_price_per_m: -1,
      cache_write_price_per_m: -1,
      cache_write_1h_price_per_m: -1,
      multiplier: 1,
    });

    // Simulate clearing the tier input rate number field (emptying emits null -> normalized to -1 inherit).
    const tierRow = [...weightsCard!.querySelectorAll<HTMLElement>('.oa-field')].find((el) => el.textContent?.includes('#1'));
    expect(tierRow).toBeTruthy();
    const inputs = [...tierRow!.querySelectorAll<HTMLInputElement>('input')];
    expect(inputs.length).toBeGreaterThanOrEqual(3);

    // Input index 1 is input_price_per_m. Set it to 5 then clear it back to ''.
    inputs[1]!.value = '5';
    inputs[1]!.dispatchEvent(new Event('input'));
    await nextTick();
    expect(form.pricingTiers[0]!.input_price_per_m).toBe(5);

    inputs[1]!.value = '';
    inputs[1]!.dispatchEvent(new Event('input'));
    await nextTick();
    expect(form.pricingTiers[0]!.input_price_per_m).toBe(-1);
    // Input stays visually empty (placeholder "-1") rather than snapping "-1" into the cursor.
    expect(inputs[1]!.value).toBe('');

    // Explicit 0 stays 0 (free), not -1, and renders "0".
    inputs[1]!.value = '0';
    inputs[1]!.dispatchEvent(new Event('input'));
    await nextTick();
    expect(form.pricingTiers[0]!.input_price_per_m).toBe(0);
    expect(inputs[1]!.value).toBe('0');

    const payload = modelPayload(form, '');
    expect(payload.pricing_mode).toBe('per_million');
    expect(payload.pricing_tiers).toHaveLength(1);
    expect(payload.pricing_tiers?.[0]?.input_price_per_m).toBe(0);

    // Clearing optional base per-million rate fields normalizes cleanly to -1 (inherit) instead of null,
    // while keeping the input blank so typing a new number does not produce "-112".
    const baseNumberInputs = [...weightsCard!.querySelectorAll<HTMLInputElement>('input[type="number"]')];
    // Order in #secWeights (per_million): 0=input, 1=output, 2=thinking, 3=cacheRead, 4=cacheWrite, 5=cacheWrite1h
    const optionalFields = [
      { idx: 2, key: 'thinkingPricePerM' as const },
      { idx: 3, key: 'cacheReadPricePerM' as const },
      { idx: 4, key: 'cacheWritePricePerM' as const },
      { idx: 5, key: 'cacheWrite1hPricePerM' as const },
    ];
    for (const { idx, key } of optionalFields) {
      expect(baseNumberInputs[idx]!.value).toBe('');
      expect(baseNumberInputs[idx]!.placeholder).toBe('-1');

      baseNumberInputs[idx]!.value = '4.25';
      baseNumberInputs[idx]!.dispatchEvent(new Event('input'));
      await nextTick();
      expect(form[key]).toBe(4.25);

      baseNumberInputs[idx]!.value = '';
      baseNumberInputs[idx]!.dispatchEvent(new Event('input'));
      await nextTick();
      expect(form[key]).toBe(-1);
      expect(baseNumberInputs[idx]!.value).toBe('');

      baseNumberInputs[idx]!.value = '12';
      baseNumberInputs[idx]!.dispatchEvent(new Event('input'));
      await nextTick();
      expect(form[key]).toBe(12);

      baseNumberInputs[idx]!.value = '0';
      baseNumberInputs[idx]!.dispatchEvent(new Event('input'));
      await nextTick();
      expect(form[key]).toBe(0);
      expect(baseNumberInputs[idx]!.value).toBe('0');
    }
  });
});

describe('ModelInfo pricing details', () => {
  it('renders request price, 1h cache write rate, and context pricing tiers', async () => {
    const model: AvailableModel = {
      id: 'm1',
      display_name: 'Claude 4.5',
      api_name: 'claude-4.5',
      description: 'Test model',
      avatar: '',
      supports_reasoning: true,
      supports_images: false,
      supports_vision: false,
      supports_streaming: true,
      supports_system_prompt: true,
      supports_tools: true,
      supports_image_gen: false,
      supports_chat_image_gen: false,
      supports_tts: false,
      supports_asr: false,
      context_window: 1000000,
      max_output_tokens: 16384,
      pricing: {
        pricing_mode: 'per_million',
        input_price_per_m: 3,
        output_price_per_m: 15,
        thinking_price_per_m: 20,
        cache_read_price_per_m: 0.3,
        cache_write_price_per_m: 3.75,
        cache_write_1h_price_per_m: 6,
        request_price: 0.05,
        price_multiplier: 1.5,
        pricing_tier_mode: 'progressive',
        pricing_tiers: [
          { up_to_tokens: 200000, input_price_per_m: 3, output_price_per_m: 15 },
          { up_to_tokens: 0, input_price_per_m: 6, output_price_per_m: 22.5, multiplier: 2 },
        ],
      },
    };
    app = createApp({ render: () => h(ModelInfo, { model }) });
    app.mount(host);
    await nextTick();

    const text = host.textContent ?? '';
    expect(text).toContain('3 / 15 (20) ×1.5');
    expect(text).toContain('0.3 / 3.75 / 6 (1h)');
    expect(text).toContain('0.05');
    expect(text).toContain('≤200k: 3/15');
    expect(text).toContain('>200k: 6/22.5 ×2');
  });
});

describe('commerce compliance disclosures on public and About screens', () => {
  const complianceConfig = {
    company_name: 'Acme AI Co., Ltd.',
    icp_number: '京ICP备20260001号',
    psb_number: '京公网安备11010502030001号',
    support_email: 'billing@acme.example',
  };

  it('builds safe disclosure links and drops unsafe protocols', () => {
    installPlugins(
      [
        commercePlugin,
        {
          name: 'unsafe-test',
          siteDisclosures: () => [{ text: 'Bad link', href: 'javascript:alert(1)' }],
        },
      ],
      { commerce: complianceConfig },
    );
    const items = pluginDisclosures();
    expect(items.find((i) => i.text === complianceConfig.company_name)?.href).toBeUndefined();
    expect(items.find((i) => i.text === complianceConfig.icp_number)?.href).toBe('https://beian.miit.gov.cn/');
    expect(items.find((i) => i.text === complianceConfig.psb_number)?.href).toContain('11010502030001');
    expect(items.find((i) => i.text === complianceConfig.support_email)?.href).toBe('mailto:billing@acme.example');
    expect(items.find((i) => i.text === 'Bad link')?.href).toBeUndefined();
  });

  it('renders compliance metadata on FrontPage, LandingView, AuthView, and AboutPanel', async () => {
    installPlugins([commercePlugin], { commerce: complianceConfig });

    const makeRouter = async () => {
      const router = createRouter({
        history: createMemoryHistory(),
        routes: [{ path: '/:pathMatch(.*)*', component: { render: () => null } }],
      });
      await router.push('/');
      await router.isReady();
      return router;
    };

    const assertRendered = (container: HTMLElement, label: string) => {
      const text = container.textContent ?? '';
      expect(text, label).toContain(complianceConfig.company_name);
      expect(text, label).toContain(complianceConfig.icp_number);
      expect(text, label).toContain(complianceConfig.psb_number);
      expect(text, label).toContain(complianceConfig.support_email);
    };

    // FrontPage
    app = createApp(FrontPage);
    app.use(await makeRouter());
    app.mount(host);
    await nextTick();
    assertRendered(host, 'FrontPage');
    app.unmount();
    host.textContent = '';

    // LandingView
    app = createApp(LandingView);
    app.use(await makeRouter());
    app.mount(host);
    await nextTick();
    assertRendered(host, 'LandingView');
    app.unmount();
    host.textContent = '';

    // AuthView
    app = createApp({ render: () => h(AuthView, { mode: 'login' }) });
    app.use(await makeRouter());
    app.mount(host);
    await nextTick();
    assertRendered(host, 'AuthView');
    app.unmount();
    host.textContent = '';

    // AboutPanel (teleports into panelHost)
    const panelHost = document.createElement('div');
    document.body.append(panelHost);
    try {
      const router = await makeRouter();
      app = createApp({
        setup() {
          providePanelHost(ref<HTMLElement | null>(panelHost));
          return () => h(AboutPanel);
        },
      });
      app.use(router);
      app.mount(host);
      await nextTick();
      assertRendered(panelHost, 'AboutPanel');
    } finally {
      app?.unmount();
      app = undefined;
      panelHost.remove();
    }
  });
});

describe('built-in commerce and moderation plugins', () => {
  it('commerce plugin declares admin page, settings, lists, and user billing panel', () => {
    expect(commercePlugin.name).toBe('commerce');
    expect(commercePlugin.adminPages?.map((p) => p.slug)).toEqual(['commerce']);
    expect(commercePlugin.userPanels?.map((p) => p.slug)).toEqual(['billing']);
    const keys = (commercePlugin.settings ?? []).flatMap((s) => s.controls.map((c) => c.key));
    expect(keys).toContain('commerce.stripe_secret_key');
    expect(keys).toContain('commerce.epay_api_url');
    expect(keys).toContain('commerce.icp_number');
    expect(commercePlugin.refusals?.coupon_invalid).toBeTypeOf('function');
  });

  it('moderation plugin declares admin page, settings, dry-run test card, and events list', () => {
    expect(moderationPlugin.name).toBe('moderation');
    expect(moderationPlugin.adminPages?.map((p) => p.slug)).toEqual(['moderation']);
    const keys = (moderationPlugin.settings ?? []).flatMap((s) => s.controls.map((c) => c.key));
    expect(keys).toContain('moderation.enabled');
    expect(keys).toContain('moderation.fail_closed');
    expect(keys).toContain('moderation.strike_action');
    expect(moderationPlugin.actionCards?.map((c) => c.id)).toEqual(['moderation-test']);
    expect(moderationPlugin.lists?.map((l) => l.id)).toEqual(['moderation-events']);
    expect(moderationPlugin.refusals?.content_blocked).toBeTypeOf('function');
  });
});
