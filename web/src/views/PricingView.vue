<script setup lang="ts">
// The model square: what this instance offers and what each group pays for
// it. Public by default, but the operator can require a session or take the
// page away; the router consults the same /api/site switches before this ever
// mounts, so a disabled square does not flash an error.
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { RouterLink, useRouter, type RouteLocationRaw } from 'vue-router';
import { ApiError } from '@/api/client';
import { fetchPricing } from '@/api/pricing';
import ModelTile from '@/chat/ModelTile.vue';
import OaSearchField from '@/components/OaSearchField.vue';
import { t, type StringKey } from '@/composables/useI18n';
import { useLatestTimeout } from '@/composables/useLatestTimeout';
import { IconCheck, IconCopy } from '@/icons';
import { copyToClipboard } from '@/lib/clipboard';
import { compactNumber } from '@/lib/format';
import {
  applyGroupMultiplier,
  filterModels,
  filterModelsByGroup,
  formatMultiplier,
  formatPrice,
  groupMultiplier,
  imagePriceMicros,
  initialGroupName,
  microsToUnits,
  requestPriceMicros,
  resolveRates,
  tierBoundLabel,
  type CapabilityFilter,
  type PricingMode,
  type PricingGroup,
  type PricingModel,
  type PricingResponse,
  type ResolvedRates,
  type ResolvedTier,
} from '@/lib/pricing';
import { currentUser, forget, siteInfo } from '@/stores/session';
import '@/styles/_pricing.scss';

const router = useRouter();
const square = ref<PricingResponse | null>(null);
const loading = ref(true);
const error = ref('');
const query = ref('');
const selectedCaps = ref<CapabilityFilter[]>([]);
const selectedGroup = ref('');
const copied = ref('');
const copyError = ref('');
const clearCopy = useLatestTimeout();

const CAPS: ReadonlyArray<{ id: CapabilityFilter; labelKey: StringKey }> = [
  { id: 'reasoning', labelKey: 'pricingReasoning' },
  { id: 'vision', labelKey: 'pricingVision' },
  { id: 'tools', labelKey: 'pricingTools' },
  { id: 'image', labelKey: 'pricingImages' },
];

// Audio filters are derived from the endpoints the catalogue actually lists,
// so a deployment without audio models shows no dead filter chips.
const AUDIO_CAPS: ReadonlyArray<{ id: CapabilityFilter; labelKey: StringKey; endpoint: string }> = [
  { id: 'speech', labelKey: 'pricingSpeech', endpoint: '/v1/audio/speech' },
  { id: 'transcription', labelKey: 'pricingTranscription', endpoint: '/v1/audio/transcriptions' },
];

const BADGES: ReadonlyArray<{ endpoint: string; labelKey: StringKey; secondary?: boolean }> = [
  // Protocol routes and metadata step back in neutral secondary badges so the
  // model's capabilities stand out; image and audio capabilities stay primary.
  { endpoint: '/v1/chat/completions', labelKey: 'pricingBadgeOpenAI', secondary: true },
  { endpoint: '/v1/responses', labelKey: 'pricingBadgeResponses', secondary: true },
  { endpoint: '/v1/messages', labelKey: 'pricingBadgeAnthropic', secondary: true },
  { endpoint: '/v1/audio/speech', labelKey: 'pricingSpeech' },
  { endpoint: '/v1/audio/transcriptions', labelKey: 'pricingTranscription' },
  { endpoint: '/v1/images/generations', labelKey: 'pricingImages' },
];

interface RateRow {
  labelKey: StringKey;
  value: string;
}

interface RateGroup {
  bound: string;
  tokenRows: RateRow[];
  request: RateRow | null;
}

interface Card {
  key: string;
  model: PricingModel;
  image: RateRow | null;
  audio: RateRow | null;
  groups: RateGroup[];
  badges: Array<{ key: string; labelKey: StringKey; secondary: boolean }>;
  tiered: boolean;
  progressive: boolean;
  tierModeKey: StringKey;
}

const signedIn = computed(() => !!currentUser.value);
// The server publishes groups that can reach a visible model and also puts a
// signed-in account's own group in current_group. Merging it into the chips
// covers a group the published list omits, so its chip stays selected and its
// multiplier still applies.
const groups = computed<PricingGroup[]>(() => {
  const published = square.value?.groups ?? [];
  const current = square.value?.current_group;
  if (!current?.name || published.some((group) => group.name === current.name)) return published;
  return [...published, current];
});
const currentGroup = computed(() => square.value?.current_group ?? null);
const multiplier = computed(() => groupMultiplier(groups.value, selectedGroup.value));
const caps = computed<ReadonlyArray<{ id: CapabilityFilter; labelKey: StringKey }>>(() => {
  const endpoints = new Set((square.value?.models ?? []).flatMap((model) => model.endpoints));
  return [
    ...CAPS,
    ...AUDIO_CAPS.filter((cap) => endpoints.has(cap.endpoint)).map(({ id, labelKey }) => ({ id, labelKey })),
  ];
});
const visible = computed(() => filterModelsByGroup(
  filterModels(square.value?.models ?? [], query.value, selectedCaps.value),
  selectedGroup.value,
));
const hasFilters = computed(() => query.value.trim() !== '' || selectedCaps.value.length > 0);
const catalogueEmpty = computed(() => (square.value?.models ?? []).length === 0);

interface GroupRates {
  input: number;
  output: number;
  thinking: number;
  cacheRead: number | null;
  cacheWrite: number | null;
  cacheWrite1h: number | null;
  request: number;
}

function tierRates(tier: ResolvedTier): GroupRates {
  return {
    input: tier.input,
    output: tier.output,
    thinking: tier.thinking,
    cacheRead: tier.cacheRead,
    cacheWrite: tier.cacheWrite,
    cacheWrite1h: tier.cacheWrite1h,
    request: tier.request,
  };
}

function buildGroup(
  bound: string,
  rates: GroupRates,
  mode: PricingMode,
  request: RateRow | null,
): RateGroup {
  const tokenRows: RateRow[] = [
    { labelKey: 'pricingInput', value: formatPrice(rates.input) },
    { labelKey: 'pricingOutput', value: formatPrice(rates.output) },
  ];
  if (mode === 'per_million') {
    if (rates.thinking !== rates.output) {
      tokenRows.push({ labelKey: 'pricingThinking', value: formatPrice(rates.thinking) });
    }
  } else if (rates.thinking > 0) {
    tokenRows.push({ labelKey: 'pricingThinking', value: formatPrice(rates.thinking) });
  }
  if (rates.cacheRead !== null && rates.cacheWrite !== null) {
    let cache = `${formatPrice(rates.cacheRead)} / ${formatPrice(rates.cacheWrite)}`;
    if (rates.cacheWrite1h !== null && rates.cacheWrite1h !== rates.cacheWrite) {
      cache += ` / ${formatPrice(rates.cacheWrite1h)} (${t('pricingCache1h')})`;
    }
    tokenRows.push({ labelKey: 'pricingCache', value: cache });
  }
  return {
    bound,
    tokenRows,
    request,
  };
}

function requestRow(request: number): RateRow | null {
  return request > 0 ? { labelKey: 'pricingRequest', value: formatPrice(request) } : null;
}

function imageRequestRow(model: PricingModel, multiplier: number, mode: PricingMode): RateRow | null {
  const hasImageEndpoint = model.endpoints.includes('/v1/images/generations')
    || model.endpoints.includes('/v1/images/edits');
  const baseRequest = model.pricing.image_request_price;
  if (!hasImageEndpoint || typeof baseRequest !== 'number' || !Number.isFinite(baseRequest)) return null;
  return {
    labelKey: 'pricingPerImage',
    value: formatPrice(microsToUnits(imagePriceMicros(baseRequest, multiplier, mode))),
  };
}

function hasAudioEndpoint(model: PricingModel): boolean {
  return model.endpoints.includes('/v1/audio/speech') || model.endpoints.includes('/v1/audio/transcriptions');
}

function audioRequestRow(model: PricingModel, multiplier: number, mode: PricingMode): RateRow | null {
  if (!hasAudioEndpoint(model)) return null;
  const baseRequest = model.pricing.audio_request_price;
  if (typeof baseRequest !== 'number' || !Number.isFinite(baseRequest)) return null;
  return {
    labelKey: 'pricingRequest',
    value: formatPrice(microsToUnits(requestPriceMicros(baseRequest, multiplier, mode))),
  };
}

function groupsFor(rates: ResolvedRates): RateGroup[] {
  if (rates.tiers.length === 0) {
    return [buildGroup('', rates, rates.mode, requestRow(rates.request))];
  }
  let previousUpTo = 0;
  return rates.tiers.map((tier) => {
    const bound = tierBoundLabel(tier, previousUpTo);
    if (tier.upToTokens > 0) previousUpTo = tier.upToTokens;
    return buildGroup(t('pricingTierInputBound', { bound }), tierRates(tier), rates.mode, requestRow(tier.request));
  });
}

const cards = computed<Card[]>(() => visible.value.map((model, index) => {
  const resolved = resolveRates(model.pricing);
  const rates = applyGroupMultiplier(resolved, multiplier.value);
  const audioCard = hasAudioEndpoint(model);
  return {
    // Usable rows are keyed by their copyable id; view-only rows have none, so
    // their display name and position keep them distinct without leaking an id.
    key: model.usable && model.api_name ? `api:${model.api_name}` : `row:${model.display_name}#${index}`,
    model,
    image: imageRequestRow(model, multiplier.value, rates.mode),
    audio: audioRequestRow(model, multiplier.value, rates.mode),
    // Pure audio rows settle per request, so their token brackets and
    // per-million unit label are not shown; valid image pricing stays.
    groups: audioCard ? [] : groupsFor(rates),
    badges: BADGES.filter((badge) => model.endpoints.includes(badge.endpoint)).map((badge) => ({ key: badge.endpoint, labelKey: badge.labelKey, secondary: badge.secondary === true })),
    tiered: audioCard ? false : rates.tiered,
    progressive: audioCard ? false : rates.tiered && rates.tierMode === 'progressive',
    tierModeKey: tierModeKey(rates),
  };
}));

function tierModeKey(rates: ResolvedRates): StringKey {
  return rates.tierMode === 'progressive' ? 'pricingTierProgressive' : 'pricingTierFlat';
}

function normalizeSelection(response: PricingResponse): void {
  if (response.groups.some((group) => group.name === selectedGroup.value)) return;
  selectedGroup.value = initialGroupName(response);
}

let alive = true;
let controller: AbortController | null = null;
onBeforeUnmount(() => {
  alive = false;
  controller?.abort();
});

async function leave(target: RouteLocationRaw): Promise<void> {
  try {
    const failure = await router.replace(target);
    if (failure && alive) error.value = t('pricingLoadFailed');
  } catch {
    if (alive) error.value = t('pricingLoadFailed');
  }
}

async function load(): Promise<void> {
  controller?.abort();
  const current = new AbortController();
  controller = current;
  loading.value = true;
  error.value = '';
  try {
    const response = await fetchPricing(current.signal);
    if (!alive || current.signal.aborted) return;
    square.value = response;
    normalizeSelection(response);
  } catch (failure) {
    // A response that lands after the reader left this page must not clear
    // their session or navigate them away from wherever they went.
    if (!alive || current.signal.aborted) return;
    if (router.currentRoute.value.path !== '/pricing') return;
    if (failure instanceof ApiError) {
      if (failure.status === 404) {
        await leave('/');
        return;
      }
      if (failure.status === 403 && failure.code === 'pricing_login_required') {
        // A stale in-memory session would otherwise bounce the sign-in
        // redirect straight back here, because the router still believes
        // somebody is signed in. Drop the local session before navigating.
        if (currentUser.value) forget();
        await leave({ path: '/login', query: { next: '/pricing' } });
        return;
      }
    }
    error.value = t('pricingLoadFailed');
  } finally {
    if (alive) loading.value = false;
  }
}

function toggleCapability(capability: CapabilityFilter): void {
  const index = selectedCaps.value.indexOf(capability);
  if (index >= 0) selectedCaps.value.splice(index, 1);
  else selectedCaps.value.push(capability);
}

function clearFilters(): void {
  query.value = '';
  selectedCaps.value = [];
}

async function copyModel(apiName: string): Promise<void> {
  copied.value = '';
  copyError.value = '';
  const success = await copyToClipboard(apiName);
  if (success) {
    copied.value = apiName;
    clearCopy(() => { if (copied.value === apiName) copied.value = ''; }, 2000);
  } else {
    copyError.value = apiName;
    clearCopy(() => { if (copyError.value === apiName) copyError.value = ''; }, 2000);
  }
}

onMounted(() => { void load(); });
</script>

<template>
  <div class="oa-pricing">
    <header class="oa-pricing-head">
      <div class="oa-pricing-brand">
        <span class="oa-pricing-site">{{ siteInfo.name }}</span>
        <h1 class="oa-pricing-title">{{ t('modelSquare') }}</h1>
      </div>
      <RouterLink v-if="signedIn" class="oa-pricing-link" to="/">{{ t('backToChat') }}</RouterLink>
      <RouterLink v-else class="oa-pricing-link" :to="{ path: '/login', query: { next: '/pricing' } }">
        {{ t('signIn') }}
      </RouterLink>
    </header>

    <main class="oa-pricing-main">
      <p v-if="loading" class="oa-pricing-state" role="status">{{ t('loading') }}</p>
      <div v-else-if="error" class="oa-pricing-state" role="alert">
        <p>{{ error }}</p>
        <button type="button" class="oa-pricing-btn" @click="load">{{ t('retry') }}</button>
      </div>
      <template v-else>
        <div class="oa-pricing-controls">
          <div class="oa-pricing-search">
            <OaSearchField v-model="query" :label="t('pricingSearch')" />
          </div>
          <div class="oa-pricing-chips" role="group" :aria-label="t('pricingGroupsLabel')">
            <button
              v-for="group in groups" :key="group.name"
              type="button" class="oa-pricing-chip" :class="{ active: group.name === selectedGroup }"
              :aria-pressed="group.name === selectedGroup" @click="selectedGroup = group.name"
            >{{ group.name }} ({{ formatMultiplier(group.billing_multiplier) }})</button>
          </div>
          <div class="oa-pricing-chips" role="group" :aria-label="t('pricingCapabilitiesLabel')">
            <button
              v-for="cap in caps" :key="cap.id"
              type="button" class="oa-pricing-chip" :class="{ active: selectedCaps.includes(cap.id) }"
              :aria-pressed="selectedCaps.includes(cap.id)" @click="toggleCapability(cap.id)"
            >{{ t(cap.labelKey) }}</button>
          </div>
          <p v-if="signedIn && currentGroup && currentGroup.name" class="oa-pricing-note">
            {{ t('pricingYourGroup') }}: {{ currentGroup.name }} ({{ formatMultiplier(currentGroup.billing_multiplier) }})
          </p>
          <p class="oa-pricing-note">{{ t('pricingCreditsNote') }}</p>
        </div>

        <div v-if="cards.length" class="oa-pricing-grid">
          <article v-for="card in cards" :key="card.key" class="oa-pricing-card">
            <div class="oa-pricing-card-head">
              <ModelTile :avatar="card.model.avatar" :name="card.model.display_name" />
              <h2 class="oa-pricing-card-name">{{ card.model.display_name }}</h2>
              <span v-if="!card.model.usable" class="oa-pricing-badge muted">{{ t('modelNotAllowedGroup') }}</span>
            </div>
            <template v-if="card.model.usable && card.model.api_name">
              <div class="oa-pricing-id">
                <code>{{ card.model.api_name }}</code>
                <button
                  type="button" class="oa-pricing-copy"
                  :aria-label="`${copied === card.model.api_name ? t('copied') : t('copy')}: ${card.model.api_name}`"
                  :title="copied === card.model.api_name ? t('copied') : t('copy')"
                  @click="copyModel(card.model.api_name)"
                >
                  <IconCheck v-if="copied === card.model.api_name" :size="13" />
                  <IconCopy v-else :size="13" />
                  <span aria-live="polite">{{ copied === card.model.api_name ? t('copied') : t('copy') }}</span>
                </button>
              </div>
              <p v-if="copyError === card.model.api_name" class="oa-pricing-note" role="status">
                {{ t('copyFailed') }}
              </p>
            </template>
            <p v-if="card.model.description" class="oa-pricing-desc">{{ card.model.description }}</p>
            <div class="oa-pricing-badges">
              <span v-for="badge in card.badges" :key="badge.key" class="oa-pricing-badge" :class="{ secondary: badge.secondary }">{{ t(badge.labelKey) }}</span>
              <span v-if="card.tiered" class="oa-pricing-badge secondary">
                {{ t('pricingTiered') }} · {{ t(card.tierModeKey) }}
              </span>
              <span v-if="card.model.context_window > 0" class="oa-pricing-badge secondary">
                {{ t('specContext') }} {{ compactNumber(card.model.context_window) }}
              </span>
            </div>
            <p v-if="card.progressive" class="oa-pricing-note">{{ t('pricingTierProgressiveNote') }}</p>
            <dl v-if="card.image" class="oa-pricing-rates oa-pricing-request oa-pricing-image">
              <div class="oa-pricing-rate">
                <dt>{{ t(card.image.labelKey) }}</dt>
                <dd>{{ card.image.value }}</dd>
              </div>
            </dl>
            <dl v-if="card.audio" class="oa-pricing-rates oa-pricing-request oa-pricing-audio">
              <div class="oa-pricing-rate">
                <dt>{{ t(card.audio.labelKey) }}</dt>
                <dd>{{ card.audio.value }}</dd>
              </div>
            </dl>
            <div v-for="(group, index) in card.groups" :key="index" class="oa-pricing-rates-block">
              <div v-if="group.bound" class="oa-pricing-tier-head">
                <span class="oa-pricing-tier-bound">{{ group.bound }}</span>
              </div>
              <dl class="oa-pricing-rates">
                <div v-for="row in group.tokenRows" :key="row.labelKey" class="oa-pricing-rate">
                  <dt>{{ t(row.labelKey) }}</dt>
                  <dd>{{ row.value }}</dd>
                </div>
              </dl>
              <p class="oa-pricing-unit">{{ t('pricingPerM') }}</p>
              <dl v-if="group.request" class="oa-pricing-rates oa-pricing-request">
                <div class="oa-pricing-rate">
                  <dt>{{ t(group.request.labelKey) }}</dt>
                  <dd>{{ group.request.value }}</dd>
                </div>
              </dl>
            </div>
          </article>
        </div>
        <div v-else class="oa-pricing-state">
          <p>{{ catalogueEmpty ? t('pricingEmptyCatalogue') : t('pricingEmpty') }}</p>
          <button v-if="hasFilters && !catalogueEmpty" type="button" class="oa-pricing-btn" @click="clearFilters">
            {{ t('pricingClearFilters') }}
          </button>
        </div>
      </template>
    </main>
  </div>
</template>
