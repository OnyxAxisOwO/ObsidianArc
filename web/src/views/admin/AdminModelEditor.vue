<script setup lang="ts">
// The panel that adds or edits one model. The page owns the state — which row
// is open, the form, whether a save is running — because opening, saving and
// the address's hash are page decisions; this file only draws the form.
//
// The form arrives as a v-model and its fields are written in place, the way
// they were when this was part of the page: the object is the page's own
// reactive form, so a field typed here is the field the page saves.

import { computed, ref } from 'vue';
import { useRouter } from 'vue-router';
import type { AdminModel, Group, Meta, ModelHealth, Provider, UsageBreakdown } from '@/admin/api';
import OaBadge from '@/components/OaBadge.vue';
import OaIconButton from '@/components/OaIconButton.vue';
import OaNumberField from '@/components/OaNumberField.vue';
import OaPanel from '@/components/OaPanel.vue';
import OaRow from '@/components/OaRow.vue';
import OaSelectField from '@/components/OaSelectField.vue';
import OaSwitchField from '@/components/OaSwitchField.vue';
import OaTextArea from '@/components/OaTextArea.vue';
import OaTextField from '@/components/OaTextField.vue';
import OaTierList from '@/components/OaTierList.vue';
import type { ListItem } from '@/components/list-items';
import { t } from '@/composables/useI18n';
import { IconCheck, IconCopy, IconPlus, IconTrash } from '@/icons';
import { maskProvider } from '@/admin/safeMode';
import AdminControlCard from './AdminControlCard.vue';
import AdminDetectModels, { type DetectedModel } from './AdminDetectModels.vue';
import ModelIconField from './ModelIconField.vue';
import ReasoningTiers from './ReasoningTiers.vue';
import { reasoningLabel } from './reasoning-labels';
import { useAdminView } from './adminView';
import type { ModelForm } from './modelForm';
import UsageBoard from './usage/UsageBoard.vue';

const props = defineProps<{
  existing: AdminModel | null;
  many: boolean;
  providers: Pick<Provider, 'id' | 'name' | 'kind' | 'enabled'>[];
  groups: Pick<Group, 'id' | 'name'>[];
  models: AdminModel[];
  meta: Meta;
  status: ModelHealth | undefined;
  users: UsageBreakdown[] | null;
  busy: boolean;
  error: string;
  idCopied: boolean;
}>();

const emit = defineEmits<{
  close: [];
  confirm: [];
  destructive: [];
  duplicate: [];
  copyId: [id: string];
}>();

const form = defineModel<ModelForm>('form', { required: true });
const detected = defineModel<DetectedModel[]>('detected', { required: true });

function addPricingTier(): void {
  form.value.pricingTiers = [
    ...form.value.pricingTiers,
    {
      up_to_tokens: form.value.pricingTiers.length === 0 ? 200000 : 0,
      input_price_per_m: form.value.inputPricePerM ?? 0,
      output_price_per_m: form.value.outputPricePerM ?? 0,
      thinking_price_per_m: -1,
      cache_read_price_per_m: -1,
      cache_write_price_per_m: -1,
      cache_write_1h_price_per_m: -1,
      multiplier: 1,
    },
  ];
}

function removePricingTier(index: number): void {
  form.value.pricingTiers = form.value.pricingTiers.filter((_, i) => i !== index);
}

// Optional per-million rates keep -1 ("inherit") in form state while showing
// blank with a "-1" placeholder so clearing a field does not snap "-1" back
// into the controlled input before the operator types a new number.
function optionalRate(value: number | null | undefined): number | null {
  return value != null && value >= 0 ? value : null;
}

const router = useRouter();
const view = useAdminView();

const panel = ref<InstanceType<typeof OaPanel> | null>(null);
const modelIDField = ref<InstanceType<typeof OaTextField> | null>(null);

const creating = computed(() => props.existing === null);

const groupItems = computed<ListItem[]>(() => props.groups.map((group) => ({
  value: group.id,
  label: group.name,
})));

// Every other model is a candidate except this one and any that is already
// routed: resolution is a single hop, so a chain would not do what the second
// link says. The server refuses both as well.
const routeChoices = computed(() => [
  { value: '', label: t('routeNone') },
  ...props.models
    .filter((entry) => entry.id !== props.existing?.id && !entry.route_to_id)
    .map((entry) => ({ value: entry.id, label: `${entry.display_name} — ${maskProvider(entry.provider_name)}` })),
]);

// Image and audio models have no token charge to fall back on: their whole
// price is per request (requestWeight in legacy mode, requestPrice in
// per_million mode), which starts at zero. Turning one of those capabilities
// on seeds a non-zero price so saving the model is not free by accident, and
// remembers the prior value so turning the last such switch off restores it.
// Editing a stored model never runs this: only the switch handlers call it.
const PER_REQUEST_SEED = { legacy: 1, per_million: 0.01 } as const;

interface PerRequestSeed {
  mode: ModelForm['pricingMode'];
  requestWeight: number;
  requestPrice: number;
}

let perRequestSeed: PerRequestSeed | null = null;

function perRequestCapabilityOn(): boolean {
  return form.value.imageGen || form.value.tts || form.value.asr;
}

function seedPerRequestPricing(): void {
  const current = form.value;
  if (perRequestSeed || !perRequestCapabilityOn()) return;
  if (current.pricingMode === 'per_million') {
    if (!current.requestPrice) {
      perRequestSeed = {
        mode: current.pricingMode,
        requestWeight: current.requestWeight ?? 0,
        requestPrice: current.requestPrice ?? 0,
      };
      current.requestPrice = PER_REQUEST_SEED.per_million;
    }
    return;
  }
  if (!current.requestWeight) {
    perRequestSeed = {
      mode: current.pricingMode,
      requestWeight: current.requestWeight ?? 0,
      requestPrice: current.requestPrice ?? 0,
    };
    current.requestWeight = PER_REQUEST_SEED.legacy;
  }
}

function restorePerRequestPricing(): void {
  const current = form.value;
  if (!perRequestSeed || perRequestCapabilityOn()) return;
  const seed = perRequestSeed;
  perRequestSeed = null;
  // A mode switch while the switch was on leaves the other mode's field alone.
  if (current.pricingMode !== seed.mode) return;
  if (seed.mode === 'per_million') {
    if (current.requestPrice === PER_REQUEST_SEED.per_million) {
      current.requestPrice = seed.requestPrice;
    }
  } else if (current.requestWeight === PER_REQUEST_SEED.legacy) {
    current.requestWeight = seed.requestWeight;
  }
}

function setImageGen(on: boolean): void {
  form.value.imageGen = on;
  if (on) seedPerRequestPricing();
  else restorePerRequestPricing();
}

function setTTS(on: boolean): void {
  form.value.tts = on;
  if (on) seedPerRequestPricing();
  else restorePerRequestPricing();
}

function setASR(on: boolean): void {
  form.value.asr = on;
  if (on) seedPerRequestPricing();
  else restorePerRequestPricing();
}

// Computed so a render does not hand the select a new array, and so the
// labels follow a change of language.
const reasoningStyleChoices = computed(() => [
  { value: '', label: t('styleInherit') },
  ...props.meta.reasoning_styles.map((value) => ({ value, label: reasoningLabel(value) })),
]);

// The page's panel slot closes this through `close`, as it would the panel
// itself, and focuses the first field when it opens one.
defineExpose({
  close: (): void => { panel.value?.close(); },
  focusModelID: (): void => { modelIDField.value?.focus({ preventScroll: true }); },
});
</script>

<template>
  <OaPanel
    ref="panel"
    :title="creating ? t('addModel') : existing!.display_name"
    :confirm-label="many ? t('addPickedN', { count: detected.length }) : creating ? t('add') : t('save')"
    :destructive-label="existing ? t('deleteLabel') : undefined"
    :destructive-confirm="existing ? t('confirmDeleteModel', { name: existing.display_name }) : undefined"
    :busy="busy"
    :error="error"
    @close="emit('close')"
    @confirm="emit('confirm')"
    @destructive="emit('destructive')"
  >
    <template v-if="existing" #actions>
      <OaIconButton class="oa-icon-btn" :label="t('duplicate')" @click="emit('duplicate')">
        <IconCopy :size="16" />
      </OaIconButton>
    </template>

    <AdminControlCard :title="t('colProvider')">
      <template v-if="creating">
        <OaSelectField
          v-model="form.providerID"
          :label="t('colProvider')"
          :options="providers.map((provider) => ({ value: provider.id, label: provider.name }))"
        />
        <!-- Detect belongs here as well as on the provider screen: this is the
             form where an upstream id has to be typed exactly, so it is where
             being handed the list saves the typing. -->
        <AdminDetectModels v-model:picked="detected" :provider-id="form.providerID" mode="pick" />
      </template>
      <!-- A field that shows a value the form cannot change. -->
      <template v-else>
        <OaRow class="oa-fact-row" :title="t('colProvider')">
          <span class="oa-row-value">{{ maskProvider(existing!.provider_name) }}</span>
        </OaRow>
        <OaRow class="oa-fact-row" :title="t('modelUniqueID')">
          <span class="oa-row-value mono" :title="existing!.id">{{ existing!.id }}</span>
          <OaIconButton
            class="oa-icon-btn tiny"
            :label="idCopied ? t('copied') : t('copy')"
            @click="emit('copyId', existing!.id)"
          >
            <IconCheck v-if="idCopied" :size="12" />
            <IconCopy v-else :size="12" />
          </OaIconButton>
        </OaRow>
      </template>
    </AdminControlCard>

    <AdminControlCard :title="t('secModelBasics')">
      <!-- With several picked, each brings its own id and name, and an API
           name could only be one model's: those fields give way to the list. -->
      <OaRow
        v-if="many"
        :title="t('addingModelsN', { count: detected.length })"
        :meta="detected.map((entry) => entry.model_id).join(', ')"
      />
      <template v-else>
        <OaTextField
          ref="modelIDField"
          v-model="form.modelID"
          :label="t('modelIDLabel')"
          placeholder="anthropic/claude-opus-5"
          :hint="t('modelIDHint')"
          monospace
        />
        <OaTextField
          v-model="form.apiName"
          :label="t('apiNameLabel')"
          :placeholder="form.modelID || 'gpt-5.6-sol'"
          :hint="t('apiNameHint')"
          monospace
        />
        <OaTextField
          v-model="form.displayName"
          :label="t('displayName')"
          placeholder="Claude Opus 5"
          :hint="t('displayNameHint')"
          :max-length="80"
        />
      </template>
      <ModelIconField v-model="form.avatar" :name="form.displayName || form.modelID" />
      <OaTextArea
        v-model="form.description"
        :label="t('description')"
        :placeholder="t('modelDescriptionPlaceholder')"
        :rows="2"
        :hint="t('modelDescriptionHint')"
      />
      <OaTextArea
        v-model="form.systemPrompt"
        :label="t('modelPromptLabel')"
        :rows="4"
        :hint="t('modelPromptHint')"
      />
    </AdminControlCard>

    <AdminControlCard :title="t('secModelShown')">
      <OaSwitchField v-model="form.enabled" :label="t('enabled')" />
      <OaSwitchField v-model="form.hidden" :label="t('modelHidden')" :hint="t('modelHiddenHint')" />
      <OaNumberField v-model="form.sortOrder" :label="t('sortOrder')" />
    </AdminControlCard>

    <!-- Why a model is down, in the panel where somebody is about to act on it. -->
    <AdminControlCard v-if="existing" :title="t('secHealth')">
      <!-- The verdict and the way to its evidence on one row; then one row per
           kind of failure, its count where a control would sit. -->
      <OaRow
        :meta="!status || status.status.samples === 0
          ? t('healthNoEvidence')
          : t('healthSummary', {
            uptime: (status.status.uptime * 100).toFixed(1),
            users: status.status.user_samples,
            system: status.status.system_samples,
          })"
      >
        <button
          type="button"
          class="oa-btn small"
          @click="router.push({ path: '/admin/logs', query: { model_id: existing.id, outcome: 'failed', window: '' } })"
        >{{ t('viewModelErrorHistory') }}</button>
      </OaRow>
      <p v-if="status?.auto_disabled" class="oa-group-flash">{{ t('healthAutoDisabled') }}</p>
      <OaRow
        v-for="failure in status?.status.errors ?? []"
        :key="failure.code"
        class="oa-error-row"
        :title="failure.code"
        :meta="failure.message || undefined"
      >
        <OaBadge tone="muted">{{ failure.count }}×</OaBadge>
      </OaRow>
    </AdminControlCard>

    <!-- Who reaches for this model, before the controls that decide who may:
         taking a model away from a group reads differently once the names of
         the people using it are on the screen. -->
    <AdminControlCard v-if="existing && users && users.length" id="secWhoUsesIt" :title="t('whoUsesIt')" :hint="t('whoUsesItHint')">
      <template v-if="view.open" #actions>
        <button type="button" class="oa-btn small" @click="view.open?.('/admin/usage', { model: existing.id })">{{ t('viewInUsage') }}</button>
      </template>
      <UsageBoard
        :rows="users" kind="user" metric="tokens" :limit="5" :reach="false"
        :selectable="!!view.open" :empty-text="t('nothingYet')"
        @select="view.open?.('/admin/usage', { model: existing.id, user: $event })"
      />
    </AdminControlCard>

    <AdminControlCard id="secGroupAccess" :title="t('secGroupAccess')">
      <OaTierList
        v-model="form.groupGrants"
        :label="t('groupsTitle')"
        :hint="t('groupAccessHint')"
        :items="groupItems"
        :empty-text="t('noGroups')"
      />
    </AdminControlCard>

    <AdminControlCard id="secCapabilities" :title="t('secCapabilities')" :hint="t('capabilitiesHint')">
      <OaSwitchField
        :model-value="form.imageGen"
        :label="t('capImageGen')"
        :hint="t('capImageGenHint')"
        @update:model-value="setImageGen"
      />
      <OaSwitchField
        v-model="form.chatImageGen"
        :label="t('capChatImageGen')"
        :hint="t('capChatImageGenHint')"
      />
      <OaSwitchField
        :model-value="form.tts"
        :label="t('capTTS')"
        :hint="t('capTTSHint')"
        @update:model-value="setTTS"
      />
      <OaSwitchField
        :model-value="form.asr"
        :label="t('capASR')"
        :hint="t('capASRHint')"
        @update:model-value="setASR"
      />
      <OaSwitchField v-model="form.reasoning" :label="t('capReasoning')" :hint="t('capReasoningHint')" />
      <OaSwitchField v-model="form.images" :label="t('capImages')" :hint="t('capImagesHint')" />
      <OaSwitchField v-model="form.vision" :label="t('capVision')" />
      <OaSwitchField v-model="form.streaming" :label="t('capStreams')" />
      <OaSwitchField v-model="form.systemPromptSupported" :label="t('capSystemPrompt')" />
      <OaSwitchField v-model="form.tools" :label="t('capTools')" />
      <OaSwitchField
        v-model="form.emulateTools"
        :label="t('capEmulateTools')"
        :hint="t('capEmulateToolsHint')"
      />
      <OaSwitchField
        v-model="form.enablePromptCache"
        :label="t('enablePromptCache')"
        :hint="t('enablePromptCacheHint')"
      />
      <OaNumberField v-model="form.contextWindow" :label="t('contextWindow')" placeholder="200000" :min="0" />
      <OaNumberField v-model="form.maxOutput" :label="t('maxOutputTokens')" placeholder="8192" :min="0" />
    </AdminControlCard>

    <AdminControlCard id="secRouting" :title="t('secRouting')">
      <OaSelectField
        v-model="form.routeTo"
        :label="t('routeTo')"
        :hint="t('routeToHint')"
        :options="routeChoices"
      />
    </AdminControlCard>

    <!-- The style and the tiers are one subject — how this model is asked to
         think — and they used to sit under Routing, which is a different one. -->
    <AdminControlCard id="secThinking" :title="t('secThinking')">
      <OaSelectField
        v-model="form.reasoningStyle"
        :label="t('reasoningStyleModel')"
        :hint="t('reasoningStyleModelHint')"
        :options="reasoningStyleChoices"
      />
      <ReasoningTiers v-model="form.tiers" />
    </AdminControlCard>

    <AdminControlCard id="secRequestOverride" :title="t('secRequestOverride')" :hint="t('requestOverrideHint')">
      <OaTextArea
        v-model="form.requestOverride"
        :label="t('requestOverride')"
        placeholder='{"reasoning_effort": "low"}'
        :rows="3"
        :hint="t('requestOverrideFieldHint')"
      />
      <OaSelectField
        v-model="form.imageResponseFormat"
        :label="t('modelImageResponseFormat')"
        :options="[
          { value: '', label: t('modelImageResponseFormatDefault') },
          { value: 'b64_json', label: t('modelImageResponseFormatB64') },
          { value: 'url', label: t('modelImageResponseFormatURL') },
          { value: 'auto', label: t('modelImageResponseFormatAuto') },
        ]"
        :hint="t('modelImageResponseFormatHint')"
      />
    </AdminControlCard>

    <AdminControlCard id="secWeights" :title="t('secWeights')" :hint="t('weightsHint')">
      <OaSelectField
        v-model="form.pricingMode"
        :label="t('pricingMode')"
        :options="[
          { value: 'legacy', label: t('pricingModeLegacy') },
          { value: 'per_million', label: t('pricingModePerMillion') },
        ]"
      />
      <template v-if="form.pricingMode === 'legacy'">
        <OaNumberField
          v-model="form.requestWeight"
          :label="t('perRequest')"
          :step="0.1"
          :min="0"
          :hint="t('perRequestHint')"
        />
        <OaNumberField v-model="form.inputWeight" :label="t('per1kInput')" :step="0.1" :min="0" />
        <OaNumberField v-model="form.outputWeight" :label="t('per1kOutput')" :step="0.1" :min="0" />
        <OaNumberField v-model="form.reasoningWeight" :label="t('per1kReasoning')" :step="0.1" :min="0" />
        <OaNumberField v-model="form.priceMultiplier" :label="t('priceMultiplier')" :step="0.1" :min="0" />
      </template>
      <template v-else>
        <OaNumberField v-model="form.inputPricePerM" :label="t('inputPricePerM')" :step="0.01" :min="0" />
        <OaNumberField v-model="form.outputPricePerM" :label="t('outputPricePerM')" :step="0.01" :min="0" />
        <OaNumberField
          :model-value="optionalRate(form.thinkingPricePerM)"
          :label="t('thinkingPricePerM')"
          placeholder="-1"
          :step="0.01"
          :min="-1"
          :hint="t('inheritRateHint')"
          @update:model-value="(v) => { form.thinkingPricePerM = v ?? -1; }"
        />
        <OaNumberField
          :model-value="optionalRate(form.cacheReadPricePerM)"
          :label="t('cacheReadPricePerM')"
          placeholder="-1"
          :step="0.01"
          :min="-1"
          @update:model-value="(v) => { form.cacheReadPricePerM = v ?? -1; }"
        />
        <OaNumberField
          :model-value="optionalRate(form.cacheWritePricePerM)"
          :label="t('cacheWritePricePerM')"
          placeholder="-1"
          :step="0.01"
          :min="-1"
          @update:model-value="(v) => { form.cacheWritePricePerM = v ?? -1; }"
        />
        <OaNumberField
          :model-value="optionalRate(form.cacheWrite1hPricePerM)"
          :label="t('cacheWrite1hPricePerM')"
          placeholder="-1"
          :step="0.01"
          :min="-1"
          @update:model-value="(v) => { form.cacheWrite1hPricePerM = v ?? -1; }"
        />
        <OaNumberField v-model="form.requestPrice" :label="t('requestPrice')" :step="0.001" :min="0" />
        <OaNumberField v-model="form.priceMultiplier" :label="t('priceMultiplier')" :step="0.05" :min="0" />
        <OaSelectField
          v-model="form.pricingTierMode"
          :label="t('pricingTierMode')"
          :options="[
            { value: 'flat', label: t('tierModeFlat') },
            { value: 'progressive', label: t('tierModeProgressive') },
          ]"
        />
        <OaRow :title="t('pricingTiers')">
          <button type="button" class="oa-btn small" @click="addPricingTier">
            <IconPlus :size="13" /><span>{{ t('addPricingTier') }}</span>
          </button>
        </OaRow>
        <div v-for="(tier, idx) in form.pricingTiers" :key="idx" class="oa-field">
          <OaRow :title="`#${idx + 1}`">
            <OaIconButton class="oa-icon-btn tiny" :label="t('deleteLabel')" @click="removePricingTier(idx)">
              <IconTrash :size="13" />
            </OaIconButton>
          </OaRow>
          <OaNumberField
            :model-value="tier.up_to_tokens > 0 ? tier.up_to_tokens : null"
            :label="t('tierUpToTokens')"
            placeholder="0"
            :min="0"
            :step="1000"
            @update:model-value="(v) => { tier.up_to_tokens = v ?? 0; }"
          />
          <OaNumberField
            :model-value="optionalRate(tier.input_price_per_m)"
            :label="t('inputPricePerM')"
            placeholder="-1"
            :min="-1"
            :step="0.01"
            @update:model-value="(v) => { tier.input_price_per_m = v ?? -1; }"
          />
          <OaNumberField
            :model-value="optionalRate(tier.output_price_per_m)"
            :label="t('outputPricePerM')"
            placeholder="-1"
            :min="-1"
            :step="0.01"
            @update:model-value="(v) => { tier.output_price_per_m = v ?? -1; }"
          />
          <OaNumberField
            :model-value="optionalRate(tier.thinking_price_per_m)"
            :label="t('thinkingPricePerM')"
            placeholder="-1"
            :min="-1"
            :step="0.01"
            @update:model-value="(v) => { tier.thinking_price_per_m = v ?? -1; }"
          />
          <OaNumberField
            :model-value="optionalRate(tier.cache_read_price_per_m)"
            :label="t('cacheReadPricePerM')"
            placeholder="-1"
            :min="-1"
            :step="0.01"
            @update:model-value="(v) => { tier.cache_read_price_per_m = v ?? -1; }"
          />
          <OaNumberField
            :model-value="optionalRate(tier.cache_write_price_per_m)"
            :label="t('cacheWritePricePerM')"
            placeholder="-1"
            :min="-1"
            :step="0.01"
            @update:model-value="(v) => { tier.cache_write_price_per_m = v ?? -1; }"
          />
          <OaNumberField
            :model-value="optionalRate(tier.cache_write_1h_price_per_m)"
            :label="t('cacheWrite1hPricePerM')"
            placeholder="-1"
            :min="-1"
            :step="0.01"
            @update:model-value="(v) => { tier.cache_write_1h_price_per_m = v ?? -1; }"
          />
          <OaNumberField
            :model-value="tier.multiplier && tier.multiplier > 0 ? tier.multiplier : null"
            :label="t('tierMultiplier')"
            placeholder="1"
            :min="0"
            :step="0.05"
            @update:model-value="(v) => { tier.multiplier = v ?? 0; }"
          />
        </div>
      </template>
    </AdminControlCard>
  </OaPanel>
</template>
