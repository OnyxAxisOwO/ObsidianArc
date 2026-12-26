import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createApp, nextTick, type App } from 'vue';
import ModelControl from '../src/chat/ModelControl.vue';
import { models, selectedID } from '../src/chat/useModels';
import { filterModels, groupFilterOptions } from '../src/chat/model-groups';
import type { AvailableModel } from '../src/chat/useModels';
import * as auth from '../src/api/auth';
import { t } from '../src/composables/useI18n';

function model(id: string, name: string, extra: Partial<AvailableModel> = {}): AvailableModel {
  return {
    id,
    display_name: name,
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
    ...extra,
  };
}

const ALPHA = model('a', 'Alpha Mini', { api_name: 'alpha-api', group_names: ['default', 'slow'] });
const BETA = model('b', 'Beta Large', { description: 'long context', api_name: 'beta-api', group_names: ['slow'] });
const GAMMA = model('c', 'Gamma', { api_name: 'gamma-api', group_names: ['default'] });

describe('group filter options', () => {
  it('offers nothing when every model belongs to the same single group', () => {
    expect(groupFilterOptions([
      model('a', 'A', { group_names: ['default'] }),
      model('b', 'B', { group_names: ['default'] }),
    ])).toEqual([]);
  });

  it('offers nothing when all visible models share the same group set', () => {
    expect(groupFilterOptions([
      model('a', 'A', { group_names: ['default', 'slow'] }),
      model('b', 'B', { group_names: ['slow', 'default'] }),
    ])).toEqual([]);
  });

  it('offers nothing when the listing carries no group tags', () => {
    expect(groupFilterOptions([model('a', 'A'), model('b', 'B')])).toEqual([]);
  });

  it('lists each group present once, in the order the listing introduces it', () => {
    expect(groupFilterOptions([ALPHA, BETA, GAMMA])).toEqual(['default', 'slow']);
  });
});

describe('filtering models by group and search', () => {
  const list = [ALPHA, BETA, GAMMA];

  it('keeps the full listing when no group is active', () => {
    expect(filterModels(list, '', '').map((m) => m.id)).toEqual(['a', 'b', 'c']);
  });

  it('narrows to models belonging to the active group', () => {
    expect(filterModels(list, '', 'slow').map((m) => m.id)).toEqual(['a', 'b']);
    expect(filterModels(list, '', 'default').map((m) => m.id)).toEqual(['a', 'c']);
  });

  it('matches a search against the group names', () => {
    expect(filterModels(list, 'slow', '').map((m) => m.id)).toEqual(['a', 'b']);
  });

  it('matches a search against the external API name', () => {
    expect(filterModels(list, 'gamma-api', '').map((m) => m.id)).toEqual(['c']);
  });

  it('still matches display name and description and combines with the active group', () => {
    expect(filterModels(list, 'large', '').map((m) => m.id)).toEqual(['b']);
    expect(filterModels(list, 'context', 'slow').map((m) => m.id)).toEqual(['b']);
    expect(filterModels(list, 'context', 'default').map((m) => m.id)).toEqual([]);
  });
});

let app: App | null = null;
let host: HTMLElement;

beforeEach(() => {
  vi.spyOn(auth, 'savePreferences').mockResolvedValue({ preferences: {} });
  document.body.textContent = '';
  host = document.createElement('div');
  document.body.appendChild(host);
  models.value = [ALPHA, BETA, GAMMA];
  selectedID.value = 'a';
});

afterEach(() => {
  app?.unmount();
  app = null;
  vi.restoreAllMocks();
});

async function enterModels(): Promise<HTMLInputElement> {
  host.querySelector<HTMLButtonElement>('.ai-model-chip')!.click();
  await nextTick();
  host.querySelector<HTMLButtonElement>('.ai-pop-model')!.click();
  await nextTick();
  await nextTick();
  return host.querySelector<HTMLInputElement>('.ai-pop-search-input')!;
}

async function openList(): Promise<HTMLInputElement> {
  app = createApp(ModelControl);
  app.mount(host);
  // Vue ignores bubbling events stamped in the same millisecond its parent
  // listener was attached; real user clicks happen after the mount task.
  await new Promise((resolve) => setTimeout(resolve, 0));
  return enterModels();
}

function rows(): string[] {
  return [...host.querySelectorAll('.ai-pop-model-row')]
    .map((node) => node.querySelector('.ai-pop-model-title .oa-marquee')?.getAttribute('title') ?? '');
}

function groupChips(): HTMLButtonElement[] {
  return [...host.querySelectorAll<HTMLButtonElement>('.ai-pop-group-chip')];
}

function chip(label: string): HTMLButtonElement {
  const found = groupChips().find((node) => node.textContent?.trim() === label);
  if (!found) throw new Error('no group chip named ' + label + ' in ' + JSON.stringify(groupChips().map((n) => n.textContent)));
  return found;
}

it('renders no group filter when the instance exposes a single group', async () => {
  models.value = [
    model('a', 'Alpha Mini', { group_names: ['default'] }),
    model('b', 'Beta Large', { group_names: ['default'] }),
  ];
  selectedID.value = 'a';
  const search = await openList();
  expect(host.querySelector('.ai-pop-groups')).toBeNull();
  expect(groupChips()).toHaveLength(0);
  search.value = 'beta';
  search.dispatchEvent(new Event('input'));
  await nextTick();
  expect(rows()).toEqual(['Beta Large']);
});

it('renders no group filter when every visible model carries the same groups', async () => {
  models.value = [
    model('a', 'Alpha Mini', { group_names: ['default', 'slow'] }),
    model('b', 'Beta Large', { group_names: ['default', 'slow'] }),
  ];
  selectedID.value = 'a';
  await openList();
  expect(host.querySelector('.ai-pop-groups')).toBeNull();
  expect(groupChips()).toHaveLength(0);
});

it('renders All plus each group when groups narrow the listing', async () => {
  await openList();
  expect(host.querySelector('.ai-pop-groups')).not.toBeNull();
  expect(groupChips().map((node) => node.textContent?.trim())).toEqual([t('modelGroupAll'), 'default', 'slow']);
});

it('narrows to the clicked group and returns focus to the search field', async () => {
  const search = await openList();
  const slow = chip('slow');
  slow.focus();
  slow.click();
  await nextTick();
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large']);
  expect(document.activeElement).toBe(search);
  expect(chip('slow').getAttribute('aria-pressed')).toBe('true');
  expect(chip(t('modelGroupAll')).getAttribute('aria-pressed')).toBe('false');
  // The popover stays open on an inside click.
  expect(host.querySelector('.ai-model-chip')!.getAttribute('aria-expanded')).toBe('true');
});

it('resets the highlight when the active group changes, so Enter picks from the narrowed list', async () => {
  // Gamma is last and selected, so opening the picker highlights index 2.
  selectedID.value = 'c';
  const search = await openList();
  expect(host.querySelector('.ai-pop-model-row.highlight')?.textContent).toContain('Gamma');
  chip('slow').click();
  await nextTick();
  expect(host.querySelector('.ai-pop-model-row.highlight')?.textContent).toContain('Alpha Mini');
  search.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
  await nextTick();
  expect(selectedID.value).toBe('a');
});

it('moves through the narrowed rows with the arrow keys after choosing a group', async () => {
  const search = await openList();
  chip('slow').click();
  await nextTick();
  search.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }));
  await nextTick();
  expect(host.querySelector('.ai-pop-model-row.highlight')?.textContent).toContain('Beta Large');
  search.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
  await nextTick();
  expect(selectedID.value).toBe('b');
});

it('restores the full listing from the All chip and resets the highlight', async () => {
  const search = await openList();
  chip('slow').click();
  await nextTick();
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large']);
  chip(t('modelGroupAll')).click();
  await nextTick();
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large', 'Gamma']);
  expect(host.querySelector('.ai-pop-model-row.highlight')?.textContent).toContain('Alpha Mini');
  expect(document.activeElement).toBe(search);
});

it('finds models by group name, external API name and display name in the search field', async () => {
  const search = await openList();
  const type = async (value: string) => {
    search.value = value;
    search.dispatchEvent(new Event('input'));
    await nextTick();
  };
  await type('slow');
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large']);
  await type('gamma-api');
  expect(rows()).toEqual(['Gamma']);
  await type('Beta');
  expect(rows()).toEqual(['Beta Large']);
});

it('highlights the current model when the picker reopens with a group chip left active', async () => {
  selectedID.value = 'c';
  await openList();
  chip('slow').click();
  await nextTick();
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large']);

  document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
  await nextTick();
  expect(host.querySelector('.ai-model-chip')!.getAttribute('aria-expanded')).toBe('false');

  const search = await enterModels();
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large', 'Gamma']);
  expect(chip(t('modelGroupAll')).getAttribute('aria-pressed')).toBe('true');
  expect(host.querySelector('.ai-pop-model-row.highlight')?.textContent).toContain('Gamma');
  search.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));
  await nextTick();
  expect(selectedID.value).toBe('c');
});

it('highlights the current model when the picker reopens with an active search query', async () => {
  selectedID.value = 'c';
  const search = await openList();
  search.value = 'beta';
  search.dispatchEvent(new Event('input'));
  await nextTick();
  expect(rows()).toEqual(['Beta Large']);

  document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
  await nextTick();

  const reopened = await enterModels();
  expect(reopened.value).toBe('');
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large', 'Gamma']);
  expect(host.querySelector('.ai-pop-model-row.highlight')?.textContent).toContain('Gamma');
});

it('drops a chosen group when it leaves the listing instead of reactivating it on a reload', async () => {
  await openList();
  chip('slow').click();
  await nextTick();
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large']);

  models.value = [
    model('d', 'Delta', { group_names: ['default'] }),
    model('e', 'Epsilon', { group_names: ['default'] }),
  ];
  await nextTick();
  expect(host.querySelector('.ai-pop-groups')).toBeNull();
  expect(rows()).toEqual(['Delta', 'Epsilon']);

  models.value = [ALPHA, BETA, GAMMA];
  await nextTick();
  expect(rows()).toEqual(['Alpha Mini', 'Beta Large', 'Gamma']);
  expect(chip(t('modelGroupAll')).getAttribute('aria-pressed')).toBe('true');
  expect(chip('slow').getAttribute('aria-pressed')).toBe('false');
});
