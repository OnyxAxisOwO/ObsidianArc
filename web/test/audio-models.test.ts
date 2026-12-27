import { describe, expect, it } from 'vitest';
import { createApp, defineComponent, h, nextTick, reactive, ref } from 'vue';
import { createMemoryHistory, createRouter } from 'vue-router';
import { blankModelForm, formFromModel, modelPayload } from '../src/views/admin/modelForm';
import type { AdminModel } from '../src/admin/api';
import AdminModelEditor from '../src/views/admin/AdminModelEditor.vue';
import { provideAdminView } from '../src/views/admin/adminView';
import { providePanelHost } from '../src/composables/usePanelHost';
import type { DetectedModel } from '../src/views/admin/AdminDetectModels.vue';

const SOURCE = {
  id: 'm1', provider_id: 'p1', provider_name: 'Prov', provider_kind: 'openai',
  model_id: 'tts-1', api_name: '', system_prompt: '', auto_disabled: false,
  display_name: 'Voice Model', description: '', avatar: '', enabled: true, hidden: false, sort_order: 0,
  route_to_id: '', reasoning_style: '', reasoning_tiers: [],
  supports_reasoning: false, supports_images: false, supports_vision: false, supports_streaming: true,
  supports_system_prompt: true, supports_tools: false, supports_image_gen: false, supports_chat_image_gen: false,
  supports_tts: true, supports_asr: false,
  emulate_tools: false, context_window: 0, max_output_tokens: 0,
  request_weight: 2, input_token_weight: 1, output_token_weight: 1, reasoning_token_weight: 1,
  pricing_mode: 'legacy', input_price_per_m: 0, output_price_per_m: 0, thinking_price_per_m: -1,
  cache_read_price_per_m: -1, cache_write_price_per_m: -1, cache_write_1h_price_per_m: -1,
  request_price: 0, price_multiplier: 1, pricing_tier_mode: 'flat', pricing_tiers: [],
  enable_prompt_cache: false,
} as AdminModel;

describe('audio capabilities in the admin model editor', () => {
  it('loads supports_tts and supports_asr into the form and sends them back', () => {
    const form = formFromModel(SOURCE, null, [], 'p1');
    expect(form.tts).toBe(true);
    expect(form.asr).toBe(false);

    const payload = modelPayload(form, '{}');
    expect(payload.supports_tts).toBe(true);
    expect(payload.supports_asr).toBe(false);

    const asrForm = formFromModel({ ...SOURCE, supports_tts: false, supports_asr: true } as AdminModel, null, [], 'p1');
    expect(asrForm.tts).toBe(false);
    expect(asrForm.asr).toBe(true);
    expect(modelPayload(asrForm, '{}').supports_asr).toBe(true);
  });

  it('defaults both audio switches off on a new model', () => {
    const form = blankModelForm();
    expect(form.tts).toBe(false);
    expect(form.asr).toBe(false);
    const payload = modelPayload(form, '{}');
    expect(payload.supports_tts).toBe(false);
    expect(payload.supports_asr).toBe(false);
  });
});

function switchInput(host: HTMLElement, label: string): HTMLInputElement {
  const field = [...host.querySelectorAll<HTMLElement>('.oa-switch-field')]
    .find((entry) => entry.textContent?.includes(label));
  if (!field) throw new Error('switch not found: ' + label);
  return field.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
}

describe('audio switches in the model editor', () => {
  it('seeds the per-request price on enable and restores it on disable', async () => {
    const host = document.createElement('div');
    document.body.append(host);
    const form = reactive(blankModelForm());
    expect(form.requestWeight).toBe(0);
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
    const app = createApp(Wrapper);
    app.use(router);
    app.mount(host);
    try {
      await nextTick();
      const tts = switchInput(host, 'Text-to-speech');
      tts.click();
      await nextTick();
      expect(form.tts).toBe(true);
      expect(form.requestWeight).toBe(1);

      // Turning the switch off restores the free weight the form started with.
      tts.click();
      await nextTick();
      expect(form.tts).toBe(false);
      expect(form.requestWeight).toBe(0);

      const asr = switchInput(host, 'Speech-to-text');
      asr.click();
      await nextTick();
      expect(form.asr).toBe(true);
      expect(form.requestWeight).toBe(1);
      asr.click();
      await nextTick();
      expect(form.asr).toBe(false);
      expect(form.requestWeight).toBe(0);

      // In per-million mode the seed goes to request_price instead, and the
      // legacy request_weight is left untouched.
      form.pricingMode = 'per_million';
      form.requestPrice = 0;
      await nextTick();
      const perMillionTTS = switchInput(host, 'Text-to-speech');
      perMillionTTS.click();
      await nextTick();
      expect(form.tts).toBe(true);
      expect(form.requestPrice).toBe(0.01);
      expect(form.requestWeight).toBe(0);
      perMillionTTS.click();
      await nextTick();
      expect(form.tts).toBe(false);
      expect(form.requestPrice).toBe(0);
    } finally {
      app.unmount();
      host.remove();
    }
  });
});
