<script setup lang="ts">
// The model square: what this instance offers and what each group pays for
// it. Public by default, but the operator can require a session or take the
// page away; the router consults the same /api/site switches before this ever
// mounts, so a disabled square does not flash an error.
import { computed, onMounted, ref } from 'vue';
import { RouterLink, useRouter } from 'vue-router';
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
  formatMultiplier,
  formatPrice,
  groupMultiplier,
  initialGroupName,
  resolveRates,
  type CapabilityFilter,
  type PricingModel,
  type PricingResponse,
  type ResolvedRates,
} from '@/lib/pricing';
import { currentUser, siteInfo } from '@/stores/session';
import '@/styles/_pricing.scss';

const router = useRouter();
const square = ref<PricingResponse | null>(null);
const loading = ref(true);
const error = ref('');
const query = ref('');
const selectedCaps = ref<CapabilityFilter[]>([]);
const selectedGroup = ref('');
const copied = ref('');
const clearCopy = useLatestTimeout();

const CAPS: ReadonlyArray<{ id: CapabilityFilter; labelKey: StringKey }> = [
  { id: 'reasoning', labelKey: 'pricingReasoning' },
  { id: 'vision', labelKey: 'pricingVision' },
  { id: 'tools', labelKey: 'pricingTools' },
  { id: 'image', labelKey: 'pricingImages' },
];

const BADGES: ReadonlyArray<{ endpoint: string; labelKey: StringKey }> = [
  { endpoint: '/v1/chat/completions', labelKey: 'pricingBadgeOpenAI' },
  { endpoint: '/v1/responses', labelKey: 'pricingBadgeResponses' },
  { endpoint: '/v1/messages', labelKey: 'pricingBadgeAnthropic' },
  { endpoint: '/v1/images/generations', labelKey: 'pricingImages' },
];

interface RateRow {
  labelKey: StringKey;
  value: string;
}

interface Card {
  model: PricingModel;
  rows: RateRow[];
  badges: StringKey[];
  tiered: boolean;
  tierModeKey: StringKey;
}

const signedIn = computed(() => !!currentUser.value);
const groups = computed(() => square.value?.groups ?? []);
const currentGroup = computed(() => square.value?.current_group ?? null);
const multiplier = computed(() => groupMultiplier(groups.value, selectedGroup.value));
const visible = computed(() => filterModels(square.value?.models ?? [], query.value, selectedCaps.value));

const cards = computed<Card[]>(() => visible.value.map((model) => {
  const rates = applyGroupMultiplier(resolveRates(model.pricing), multiplier.value);
  const rows: RateRow[] = [
    { labelKey: 'pricingInput', value: formatPrice(rates.input) },
    { labelKey: 'pricingOutput', value: formatPrice(rates.output) },
  ];
  if (rates.mode === 'per_million') {
    if (rates.thinking !== rates.output) rows.push({ labelKey: 'pricingThinking', value: formatPrice(rates.thinking) });
  } else if (rates.thinking > 0) {
    rows.push({ labelKey: 'pricingThinking', value: formatPrice(rates.thinking) });
  }
  if (rates.cacheRead !== null && rates.cacheWrite !== null) {
    rows.push({
      labelKey: 'pricingCache',
      value: `${formatPrice(rates.cacheRead)} / ${formatPrice(rates.cacheWrite)}`,
    });
  }
  if (rates.request > 0) rows.push({ labelKey: 'pricingRequest', value: formatPrice(rates.request) });
  return {
    model,
    rows,
    badges: BADGES.filter((badge) => model.endpoints.includes(badge.endpoint)).map((badge) => badge.labelKey),
    tiered: rates.tiered,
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

async function load(): Promise<void> {
  loading.value = true;
  error.value = '';
  try {
    const response = await fetchPricing();
    square.value = response;
    normalizeSelection(response);
  } catch (failure) {
    if (failure instanceof ApiError) {
      if (failure.status === 404) {
        void router.replace('/');
        return;
      }
      if (failure.status === 403 && failure.code === 'pricing_login_required') {
        void router.replace({ path: '/login', query: { next: '/pricing' } });
        return;
      }
    }
    error.value = t('pricingLoadFailed');
  } finally {
    loading.value = false;
  }
}

function toggleCapability(capability: CapabilityFilter): void {
  const index = selectedCaps.value.indexOf(capability);
  if (index >= 0) selectedCaps.value.splice(index, 1);
  else selectedCaps.value.push(capability);
}

async function copyModel(apiName: string): Promise<void> {
  const success = await copyToClipboard(apiName);
  if (!success) return;
  copied.value = apiName;
  clearCopy(() => { copied.value = ''; }, 2000);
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
          <div class="oa-pricing-chips">
            <button
              v-for="group in groups" :key="group.name"
              type="button" class="oa-pricing-chip" :class="{ active: group.name === selectedGroup }"
              :aria-pressed="group.name === selectedGroup" @click="selectedGroup = group.name"
            >{{ group.name }} ({{ formatMultiplier(group.billing_multiplier) }})</button>
          </div>
          <div class="oa-pricing-chips">
            <button
              v-for="cap in CAPS" :key="cap.id"
              type="button" class="oa-pricing-chip" :class="{ active: selectedCaps.includes(cap.id) }"
              :aria-pressed="selectedCaps.includes(cap.id)" @click="toggleCapability(cap.id)"
            >{{ t(cap.labelKey) }}</button>
          </div>
          <p v-if="signedIn && currentGroup" class="oa-pricing-note">
            {{ t('pricingYourGroup') }}: {{ currentGroup.name }} ({{ formatMultiplier(currentGroup.billing_multiplier) }})
          </p>
        </div>

        <div v-if="cards.length" class="oa-pricing-grid">
          <article v-for="card in cards" :key="card.model.api_name" class="oa-pricing-card">
            <div class="oa-pricing-card-head">
              <ModelTile :avatar="card.model.avatar" :name="card.model.display_name" />
              <h2 class="oa-pricing-card-name">{{ card.model.display_name }}</h2>
              <span v-if="!card.model.usable" class="oa-pricing-badge muted">{{ t('modelNotAllowedGroup') }}</span>
            </div>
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
                <span>{{ copied === card.model.api_name ? t('copied') : t('copy') }}</span>
              </button>
            </div>
            <p v-if="card.model.description" class="oa-pricing-desc">{{ card.model.description }}</p>
            <div class="oa-pricing-badges">
              <span v-for="key in card.badges" :key="key" class="oa-pricing-badge">{{ t(key) }}</span>
              <span v-if="card.tiered" class="oa-pricing-badge">
                {{ t('pricingTiered') }} · {{ t(card.tierModeKey) }}
              </span>
              <span v-if="card.model.context_window > 0" class="oa-pricing-badge">
                {{ t('specContext') }} {{ compactNumber(card.model.context_window) }}
              </span>
            </div>
            <dl class="oa-pricing-rates">
              <div v-for="row in card.rows" :key="row.labelKey" class="oa-pricing-rate">
                <dt>{{ t(row.labelKey) }}</dt>
                <dd>{{ row.value }}</dd>
              </div>
            </dl>
            <p class="oa-pricing-unit">{{ t('pricingPerM') }}</p>
          </article>
        </div>
        <p v-else class="oa-pricing-state">{{ t('pricingEmpty') }}</p>
      </template>
    </main>
  </div>
</template>
