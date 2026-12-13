<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import ModelTile from './ModelTile.vue';
import OaScrollArea from '@/components/OaScrollArea.vue';
import { IconCheck, IconChevron, IconCopy } from '@/icons';
import { t } from '@/composables/useI18n';
import { useLatestTimeout } from '@/composables/useLatestTimeout';
import { copyToClipboard } from '@/lib/clipboard';
import { compactNumber } from '@/lib/format';
import type { AvailableModel } from './useModels';
import '@/styles/_model-info.scss';

const props = defineProps<{ model: AvailableModel }>();
defineEmits<{ close: [] }>();
const copied = ref('');
const copyError = ref(false);
const clearCopy = useLatestTimeout();
watch(() => props.model.id, () => { copied.value = ''; copyError.value = false; });

// Exact counts remain selectable and copyable instead of losing precision to
// the abbreviated figures used in the compact model list.
const specs = computed(() => {
  const model = props.model;
  const can = [
    model.supports_images && t('specVision'),
    model.supports_reasoning && t('specReasoning'),
    model.supports_tools && t('specTools'),
    model.supports_chat_image_gen && t('canImageGen'),
  ].filter(Boolean).join(' · ');
  const p = model.pricing;
  const priceLine = p
    ? `${p.input_price_per_m} / ${p.output_price_per_m}${p.thinking_price_per_m >= 0 ? ` (${p.thinking_price_per_m})` : ''}${p.price_multiplier !== 1 ? ` ×${p.price_multiplier}` : ''}`
    : '';
  const hasCachePricing = !!p && (p.cache_read_price_per_m >= 0 || p.cache_write_price_per_m >= 0 || p.cache_write_1h_price_per_m >= 0);
  const cacheLine = hasCachePricing && p
    ? `${p.cache_read_price_per_m >= 0 ? p.cache_read_price_per_m : p.input_price_per_m} / ${p.cache_write_price_per_m >= 0 ? p.cache_write_price_per_m : p.input_price_per_m}${p.cache_write_1h_price_per_m >= 0 ? ` / ${p.cache_write_1h_price_per_m} (1h)` : ''}`
    : '';
  const requestLine = p && p.request_price > 0 ? String(p.request_price) : '';
  let tiersLine = '';
  if (p?.pricing_tiers?.length) {
    let prevBound = 0;
    const parts = p.pricing_tiers.map((tier) => {
      const bound = tier.up_to_tokens > 0
        ? `≤${compactNumber(tier.up_to_tokens)}`
        : prevBound > 0 ? `>${compactNumber(prevBound)}` : '∞';
      if (tier.up_to_tokens > 0) prevBound = tier.up_to_tokens;
      const inRate = tier.input_price_per_m >= 0 ? tier.input_price_per_m : p.input_price_per_m;
      const outRate = tier.output_price_per_m >= 0 ? tier.output_price_per_m : p.output_price_per_m;
      const mult = tier.multiplier && tier.multiplier !== 1 ? ` ×${tier.multiplier}` : '';
      return `${bound}: ${inRate}/${outRate}${mult}`;
    });
    const modeLabel = p.pricing_tier_mode === 'progressive' ? t('pricingTierProgressive') : t('pricingTierFlat');
    tiersLine = `${modeLabel} · ${parts.join('; ')}`;
  }
  return [
    { label: t('specContext'), value: model.context_window > 0 ? String(model.context_window) : '' },
    { label: t('specOutput'), value: model.max_output_tokens > 0 ? String(model.max_output_tokens) : '' },
    { label: t('pricingPerM'), value: priceLine },
    { label: t('pricingCache'), value: cacheLine },
    { label: t('pricingRequest'), value: requestLine },
    { label: t('pricingTiersLabel'), value: tiersLine },
    { label: t('apiNameLabel'), value: model.api_name ?? '', copy: true },
    { label: t('specCan'), value: can },
  ].filter((row) => row.value);
});

async function copy(apiOnly = false): Promise<void> {
  const model = props.model;
  const content = apiOnly ? model.api_name! : [
    model.display_name, model.description,
    ...specs.value.map((row) => `${row.label}: ${row.value}`),
  ].filter(Boolean).join('\n');
  const success = await copyToClipboard(content);
  if (props.model.id !== model.id) return;
  copyError.value = !success;
  if (success) {
    copied.value = apiOnly ? 'api' : 'all';
    clearCopy(() => { copied.value = ''; }, 2000);
  }
}
</script>

<template>
  <div class="ai-model-info-head">
    <button type="button" class="ai-pop-back" :aria-label="t('back')" @click="$emit('close')">
      <IconChevron :size="14" />
    </button>
    <span>{{ t('modelInfo') }}</span>
  </div>
  <OaScrollArea wrap-class="ai-model-info-wrap" scroll-class="ai-model-info-content">
    <div class="ai-model-info-title">
      <ModelTile :avatar="model.avatar" :name="model.display_name" />
      <strong>{{ model.display_name }}</strong>
    </div>
    <p v-if="model.description" class="ai-model-info-description">{{ model.description }}</p>
    <p v-if="model.usable === false" class="ai-pop-note">{{ t('modelNotAllowedGroup') }}</p>
    <dl class="ai-model-info-spec">
      <div v-for="row in specs" :key="row.label">
        <dt>{{ row.label }}</dt>
        <dd>
          <span>{{ row.value }}</span>
          <button
            v-if="row.copy" type="button" class="ai-pop-model-info ai-model-info-api-copy"
            :aria-label="`${copied === 'api' ? t('copied') : t('copy')}: ${t('apiNameLabel')}`"
            :title="copied === 'api' ? t('copied') : t('copy')" @click="copy(true)"
          ><IconCheck v-if="copied === 'api'" :size="13" /><IconCopy v-else :size="13" /></button>
        </dd>
      </div>
    </dl>
    <button type="button" class="ai-model-info-copy" aria-live="polite" @click="copy()">
      <IconCheck v-if="copied === 'all'" :size="14" /><IconCopy v-else :size="14" />
      {{ copied === 'all' ? t('copied') : t('modelInfoCopy') }}
    </button>
    <p v-if="copyError" class="ai-pop-note" role="status">{{ t('copyFailed') }}</p>
  </OaScrollArea>
</template>
