import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { chatModels, currentModel, loadModels, models, modelsListed, restorePreferences, selectModel, selectedID } from '../src/chat/useModels';
import { forget } from '../src/stores/session';
import { currentPreferences } from '../src/stores/session';
import type { AvailableModel } from '../src/chat/useModels';

// Being able to generate in the image lab and being able to hold a
// conversation are two different capabilities, and for a while one flag stood
// for both: ticking "image generation" so a model could be used in the lab
// took it out of the composer's picker entirely, which is not what an operator
// ticking that box is asking for. Most models that draw can also talk.
//
// What a conversation shows is the other flag, supports_chat_image_gen, and
// it is a tag rather than a gate.

function model(id: string, extra: Partial<AvailableModel> = {}): AvailableModel {
  return {
    id,
    display_name: id,
    description: '',
    avatar: '',
    supports_reasoning: false,
    supports_images: false,
    supports_vision: false,
    supports_streaming: true,
    supports_system_prompt: true,
    supports_tools: false,
    supports_image_gen: false,
    supports_chat_image_gen: false,
    supports_tts: false,
    supports_asr: false,
    context_window: 0,
    max_output_tokens: 0,
    ...extra,
  };
}

const PAINTER = model('painter', { supports_image_gen: true });
const TALKER = model('talker');
const SPEAKER = model('speaker', { supports_tts: true });
const LISTENER = model('listener', { supports_asr: true });
// An older server predates the audio flags; a model payload without them is a
// chat model, not an audio one.
const LEGACY_API_MODEL: AvailableModel = {
  id: 'legacy',
  display_name: 'Legacy',
  description: '',
  avatar: '',
  supports_reasoning: false,
  supports_images: false,
  supports_vision: false,
  supports_streaming: true,
  supports_system_prompt: true,
  supports_tools: false,
  supports_image_gen: false,
  supports_chat_image_gen: false,
  context_window: 0,
  max_output_tokens: 0,
};

function answerWith(list: AvailableModel[]): void {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ models: list }), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  })));
}

afterEach(() => {
  vi.unstubAllGlobals();
  models.value = [];
  selectedID.value = '';
});

describe('which models a conversation may use', () => {
  it('keeps a model the image lab can use', async () => {
    answerWith([PAINTER, TALKER]);
    await loadModels();

    expect(models.value.map((entry) => entry.id)).toEqual(['painter', 'talker']);
    // It is the first usable model, so it is what the composer settles on —
    // it used to be skipped over as though it were not a chat model at all.
    expect(selectedID.value).toBe('painter');
    expect(currentModel.value?.id).toBe('painter');
  });

  it('lets one be chosen outright', () => {
    models.value = [PAINTER, TALKER];
    selectedID.value = 'talker';
    selectModel('painter');
    expect(selectedID.value).toBe('painter');
  });

  it('still falls back when the remembered model is gone', async () => {
    selectedID.value = 'retired';
    answerWith([TALKER]);
    await loadModels();
    expect(selectedID.value).toBe('talker');
  });

  it('reports no model when there is nothing usable', async () => {
    answerWith([model('shelved', { usable: false })]);
    await loadModels();
    expect(selectedID.value).toBe('');
    // What the composer reads to decide whether it can send at all.
    expect(currentModel.value).toBeNull();
  });

  it('treats a model missing the optional audio capability fields as a chat model', async () => {
    answerWith([LEGACY_API_MODEL, SPEAKER]);
    await loadModels();

    expect(chatModels.value.map((entry) => entry.id)).toEqual(['legacy']);
    expect(selectedID.value).toBe('legacy');
    expect(currentModel.value?.id).toBe('legacy');
  });

  it('keeps audio models in the catalogue but out of the chat picker', async () => {
    answerWith([SPEAKER, TALKER, LISTENER, PAINTER]);
    await loadModels();

    // /api/models still carries them for API keys and the backoffice.
    expect(models.value.map((entry) => entry.id)).toEqual(['speaker', 'talker', 'listener', 'painter']);
    expect(chatModels.value.map((entry) => entry.id)).toEqual(['talker', 'painter']);
    expect(selectedID.value).toBe('talker');
    expect(currentModel.value?.id).toBe('talker');
  });

  it('leaves the picker empty rather than selecting an audio model when only audio models exist', async () => {
    answerWith([SPEAKER, LISTENER]);
    await loadModels();

    expect(models.value.map((entry) => entry.id)).toEqual(['speaker', 'listener']);
    expect(chatModels.value).toEqual([]);
    expect(selectedID.value).toBe('');
    expect(currentModel.value).toBeNull();
  });

  it('refuses to select an audio model outright', () => {
    models.value = [SPEAKER, TALKER];
    selectModel('speaker');
    expect(selectedID.value).toBe('');
    selectModel('talker');
    expect(selectedID.value).toBe('talker');
  });

  it('falls back from a remembered audio model when a new conversation starts', () => {
    models.value = [SPEAKER, TALKER, PAINTER];
    currentPreferences.value = { default_model_id: 'speaker' };
    restorePreferences(true);
    expect(selectedID.value).toBe('talker');
    currentPreferences.value = {};
  });
});

describe('reservationEstimate and priciest calculations', () => {
  function adminModel(id: string, req: number, out: number, maxOut: number): any {
    return {
      id,
      provider_id: 'p1',
      provider_name: 'P1',
      model_id: id,
      display_name: id,
      enabled: true,
      max_output_tokens: maxOut,
      request_weight: req,
      output_token_weight: out,
    };
  }

  it('caps reservation ceiling at 4096 so large output limits do not inflate the deposit', async () => {
    const { reservationEstimate, priciest } = await import('../src/views/admin/shared');

    const deepseek = adminModel('deepseek', 1, 1, 256004);
    // 1 + (4096 / 1000) * 1 = 5.096
    expect(reservationEstimate(deepseek)).toBeCloseTo(5.096, 3);

    const claude = adminModel('claude', 0, 15, 0);
    // 0 + (4096 / 1000) * 15 = 61.44
    expect(reservationEstimate(claude)).toBeCloseTo(61.44, 2);

    const small = adminModel('small', 0, 2, 1000);
    // 0 + (1000 / 1000) * 2 = 2
    expect(reservationEstimate(small)).toBe(2);

    expect(priciest([deepseek, claude, small])?.id).toBe('claude');
  });

  // The same table internal/model's TestWorstCaseMatchesTheSharedTable reads,
  // so the estimate here cannot drift from what the server reserves.
  it('reserves what the server reserves', async () => {
    const { reservationEstimate } = await import('../src/views/admin/shared');
    const table = JSON.parse(readFileSync(resolve(__dirname, '../../internal/model/testdata/worst_case.json'), 'utf8')) as {
      max_output_tokens: number; request_weight: number; output_token_weight: number; credits: number;
    }[];
    expect(table.length).toBeGreaterThan(0);
    for (const row of table) {
      const entry = adminModel('m', row.request_weight, row.output_token_weight, row.max_output_tokens);
      expect(reservationEstimate(entry)).toBeCloseTo(row.credits, 9);
    }
  });

  it('lists the dearest few, dearest first', async () => {
    const { priciestFew } = await import('../src/views/admin/shared');
    const models = [adminModel('a', 0, 1, 0), adminModel('b', 0, 3, 0), adminModel('c', 0, 2, 0)];
    expect(priciestFew(models, 2).map((m) => m.id)).toEqual(['b', 'c']);
    expect(models.map((m) => m.id)).toEqual(['a', 'b', 'c']);
  });
});

describe('the price list the allowance forms read', () => {
  // The empty answer of a failed lookup is shown as "no price" and it used to
  // stay that way until sign-out; the next form asks again instead.
  it('asks again after a failed lookup, and keeps a good answer', async () => {
    const { adminApi } = await import('../src/admin/api');
    const { pricedModels } = await import('../src/views/admin/shared');
    const lookup = vi.spyOn(adminApi, 'models')
      .mockRejectedValueOnce(new Error('upstream down'))
      .mockResolvedValueOnce({ models: [{ id: 'm1', enabled: true }, { id: 'off', enabled: false }] } as never);
    try {
      expect(await pricedModels()).toEqual([]);
      expect((await pricedModels()).map((entry) => entry.id)).toEqual(['m1']);
      expect(await pricedModels()).toHaveLength(1);
      expect(lookup).toHaveBeenCalledTimes(2);
    } finally {
      lookup.mockRestore();
    }
  });
});

describe('whether the list has answered yet', () => {
  // The flag is module state, and sign-out is the only thing that clears it.
  beforeEach(() => {
    forget();
  });

  it('is not known while the list is still on its way', async () => {
    let answer: (response: Response) => void = () => {};
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>((resolve) => { answer = resolve; })));
    expect(modelsListed.value).toBe(false);

    const pending = loadModels();
    expect(modelsListed.value).toBe(false);

    answer(new Response(JSON.stringify({ models: [TALKER] }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    }));
    await pending;
    expect(modelsListed.value).toBe(true);
  });

  it('counts a list that failed as an answer, so the setup card still shows', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => {
      throw new TypeError('offline');
    }));
    await expect(loadModels()).rejects.toThrow();
    expect(modelsListed.value).toBe(true);
  });

  it('starts over for the next account', async () => {
    answerWith([TALKER]);
    await loadModels();
    expect(modelsListed.value).toBe(true);

    forget();
    expect(modelsListed.value).toBe(false);
  });
});
