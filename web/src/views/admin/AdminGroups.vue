<script setup lang="ts">
// Groups: who may use which models, and what allowance they share.
//
// Nothing is named in advance. There is no Free and no Pro anywhere in the
// source; an instance starts with one group called Default and an
// administrator makes whatever the deployment actually needs.
//
// A group's quota lives in the same panel as its permissions, because they
// are the same decision — "what does this tier get" — and splitting them
// across two screens makes an operator hold half the answer in their head.

import { computed, nextTick, onMounted, ref } from 'vue';
import {
  adminApi, emptyPolicy,
  type AdminModel, type BillingMode, type Group, type QuotaLimits, type QuotaPolicy, type QuotaWindowKind,
  type AdminGroupInput,
} from '@/admin/api';
import OaBadge from '@/components/OaBadge.vue';
import OaBadgeRow from '@/components/OaBadgeRow.vue';
import OaBulkBar from '@/components/OaBulkBar.vue';
import OaCellStack from '@/components/OaCellStack.vue';
import OaFormSection from '@/components/OaFormSection.vue';
import OaNumberField from '@/components/OaNumberField.vue';
import OaPanel from '@/components/OaPanel.vue';
import OaSelectField from '@/components/OaSelectField.vue';
import OaSwitchField from '@/components/OaSwitchField.vue';
import OaTable from '@/components/OaTable.vue';
import OaTextArea from '@/components/OaTextArea.vue';
import OaTextField from '@/components/OaTextField.vue';
import OaTierList from '@/components/OaTierList.vue';
import type { ListItem } from '@/components/list-items';
import type { Column } from '@/components/table-types';
import { t, tn } from '@/composables/useI18n';
import { useBulk } from '@/composables/useBulk';
import { usePanelSlot } from '@/composables/usePanelSlot';
import { maskProvider } from '@/admin/safeMode';
import { QUOTA_WINDOWS as WINDOWS, windowFigure } from '@/admin/quota';
import AdminFailure from './AdminFailure.vue';
import CreditsField from './CreditsField.vue';
import GroupMembers from './GroupMembers.vue';
import { useAdminView } from './adminView';
import { failureText, runLoad, runRemove } from './shared';


const view = useAdminView();
view.setTitle(() => t('groupsTitle'), () => t('groupsSubtitle'));

const groups = ref<Group[]>([]);
const policies = ref<QuotaPolicy[]>([]);
const models = ref<Pick<AdminModel, 'id' | 'display_name' | 'model_id' | 'enabled' | 'provider_name'>[]>([]);
const error = ref('');
const loaded = ref(false);

const { open: panelOpen, key: panelKey, show: showPanel, hide: hidePanel, closed: panelClosed } = usePanelSlot();
const existing = ref<Group | null>(null);
let panelRevision = 0;
let savedQuota = '';
const busy = ref(false);
const panelError = ref('');
const nameField = ref<InstanceType<typeof OaTextField> | null>(null);

interface WindowForm {
  override: boolean;
  enabled: boolean;
  requests: number | null;
  tokens: number | null;
  credits: number | null;
}

const form = ref({
  name: '',
  description: '',
  isDefault: false,
  allowAll: false,
  apiAccess: true,
  allowStats: true,
  allowDelete: true,
  allowTerminal: true,
  showExpiry: true,
  billingMode: 'quota_then_wallet' as BillingMode,
  billingMultiplier: 1 as number | null,
  sortOrder: 0 as number | null,
  grants: {} as Record<string, 'use' | 'view'>,
  rpm: null as number | null,
  tpm: null as number | null,
  windows: {} as Record<QuotaWindowKind, WindowForm>,
});

const creating = computed(() => existing.value === null);

const modelItems = computed<ListItem[]>(() => models.value.map((model) => ({
  value: model.id,
  label: model.display_name,
  sub: `${maskProvider(model.provider_name)} · ${model.model_id}`,
})));

function windowLabel(kind: QuotaWindowKind): string {
  return kind === '5h' ? t('every5h') : kind === '1w' ? t('everyWeek') : t('everyMonth');
}

function policyFor(groupID: string): QuotaPolicy {
  return policies.value.find((policy) => policy.scope === 'group' && policy.scope_id === groupID)
    ?? emptyPolicy('group', groupID);
}

const columns = computed<Array<Column<Group>>>(() => [
  { key: 'group', header: t('colGroup') },
  // Leave room for the group name when the member panel narrows the table.
  { key: 'members', header: t('colMembers'), text: (row) => String(row.members), numeric: true, width: '84px' },
  { key: 'models', header: t('colModels'), width: '120px' },
  { key: 'limits', header: t('colLimits'), secondary: true, width: '220px' },
]);

function limitBadges(policy: QuotaPolicy): string[] {
  const parts: string[] = [];
  if (policy.rpm) parts.push(t('perMinute', { count: policy.rpm }));
  for (const kind of WINDOWS) {
    const limits = policy.windows[kind];
    if (limits?.enabled === false) parts.push(kind + ' · ' + t('disabled'));
    if (!limits?.enabled) continue;
    // A window can carry requests and tokens at once, and each figure the
    // operator set is its own badge; one badge would hide the rest.
    const figures: string[] = [];
    if (limits.requests !== null && limits.requests !== undefined) figures.push(t('boardRequests', { count: limits.requests }));
    if (limits.tokens !== null && limits.tokens !== undefined) figures.push(t('boardTokens', { count: limits.tokens }));
    if (limits.credits !== null && limits.credits !== undefined) figures.push(String(limits.credits));
    if (!figures.length) parts.push(kind);
    for (const figure of figures) parts.push(`${kind}: ${figure}`);
  }
  if (!parts.length) parts.push(t('inherits'));
  return parts;
}

function open(row: Group | null): void {
  panelRevision++;
  busy.value = false;
  existing.value = row;
  panelError.value = '';
  const policy = row ? policyFor(row.id) : emptyPolicy('group', '');

  const grants: Record<string, 'use' | 'view'> = {};
  if (row?.model_grants && row.model_grants.length > 0) {
    for (const grant of row.model_grants) {
      if (grant.access === 'use' || grant.access === 'view') grants[grant.model_id] = grant.access;
    }
  } else if (row?.model_ids) {
    for (const id of row.model_ids) grants[id] = 'use';
  }

  const windows = {} as Record<QuotaWindowKind, WindowForm>;
  for (const kind of WINDOWS) {
    const limits: QuotaLimits = policy.windows[kind]
      ?? { enabled: null, requests: null, tokens: null, credits: null };
    windows[kind] = {
      override: limits.enabled != null,
      enabled: limits.enabled === true,
      requests: limits.requests,
      tokens: limits.tokens,
      credits: limits.credits,
    };
  }

  form.value = {
    name: row?.name ?? '',
    description: row?.description ?? '',
    isDefault: row?.is_default ?? false,
    allowAll: row?.allow_all_models ?? false,
    // Ticked for a new group, matching the column default: the instance-wide
    // switch is the deliberate act, and this narrows it rather than standing
    // in for it.
    apiAccess: row?.api_access ?? true,
    // What members may do with the interface, as opposed to which models they
    // may reach. Both default to on, so a new group can do everything an
    // existing one can until somebody takes it away.
    allowStats: row?.allow_stats ?? true,
    allowDelete: row?.allow_delete_conversations ?? true,
    allowTerminal: row?.allow_terminal ?? true,
    showExpiry: row?.show_expiry ?? true,
    billingMode: row?.billing_mode ?? 'quota_then_wallet',
    billingMultiplier: row?.billing_multiplier ?? 1,
    sortOrder: row?.sort_order ?? 0,
    grants,
    rpm: policy.rpm,
    tpm: policy.tpm,
    windows,
  };

  savedQuota = row ? JSON.stringify(quotaInput()) : '';
  showPanel();
  void nextTick(() => nameField.value?.focus({ preventScroll: true }));
}

/**
 * The panel slides away and the table is refetched where it stands, rather
 * than the page being mounted again — which put the reader back at the top.
 */
function finish(): void {
  panelRevision++;
  hidePanel();
  void load();
}

// --- several at once ----------------------------------------------------------------

const bulk = useBulk(() => groups.value, (row) => row.id);

// The default group is not exempted here: the server refuses it with its own
// reason, which the bar then shows, and the rule stays in one place.
function bulkRemove(): Promise<void> {
  return bulk.run((row) => adminApi.deleteGroup(row.id), load);
}

function quotaInput() {
  return {
    rpm: form.value.rpm,
    tpm: form.value.tpm,
    windows: Object.fromEntries(WINDOWS.map((kind) => [kind, {
      enabled: form.value.windows[kind].override ? form.value.windows[kind].enabled : null,
      requests: windowFigure(form.value.windows[kind].requests),
      tokens: windowFigure(form.value.windows[kind].tokens),
      credits: windowFigure(form.value.windows[kind].credits),
    }])),
  };
}

async function save(): Promise<void> {
  // rpm, tpm, requests and tokens reach the server as int64s, and a fraction or
  // a negative figure is refused only after the group exists, which leaves a
  // group with no policy and a retry that cannot finish it, so both are checked
  // before anything is sent. Credits are a float64, so they take fractions and
  // are checked only for sign.
  const counts: Array<number | null> = [form.value.rpm, form.value.tpm];
  const credits: Array<number | null> = [];
  for (const kind of WINDOWS) {
    const window = form.value.windows[kind];
    counts.push(window.requests, window.tokens);
    credits.push(window.credits);
  }
  if (!counts.every((figure) => figure === null || Number.isSafeInteger(figure))) {
    panelError.value = t('groupQuotaNotWhole');
    return;
  }
  if (
    !counts.every((figure) => figure === null || figure >= 0)
    || !credits.every((figure) => figure === null || (Number.isFinite(figure) && figure >= 0))
  ) {
    panelError.value = t('groupQuotaNegative');
    return;
  }

  busy.value = true;
  panelError.value = '';
  const wasCreating = creating.value;
  const revision = panelRevision;
  const targetID = existing.value?.id;
  const quota = quotaInput();
  const saveQuota = JSON.stringify(quota) !== savedQuota;
  try {
    const modelGrants = form.value.allowAll
      ? []
      : Object.entries(form.value.grants).map(([model_id, access]) => ({ model_id, access }));
    const modelIDs = form.value.allowAll
      ? []
      : Object.entries(form.value.grants).filter(([, access]) => access === 'use').map(([id]) => id);

    const payload: AdminGroupInput = {
      name: form.value.name.trim(),
      description: form.value.description.trim(),
      is_default: form.value.isDefault,
      allow_all_models: form.value.allowAll,
      api_access: form.value.apiAccess,
      allow_stats: form.value.allowStats,
      allow_delete_conversations: form.value.allowDelete,
      allow_terminal: form.value.allowTerminal,
      show_expiry: form.value.showExpiry,
      billing_mode: form.value.billingMode,
      billing_multiplier: form.value.billingMultiplier ?? 1,
      sort_order: form.value.sortOrder ?? 0,
      model_ids: modelIDs,
      model_grants: modelGrants,
    };

    const saved = wasCreating
      ? (await adminApi.createGroup(payload)).group
      : (await adminApi.updateGroup(targetID!, payload)).group;
    // Once created, a retry must update this group. Creating it again would
    // be refused by the unique name index, and the group would be left with
    // no quota policy and no way back to it from this panel.
    if (wasCreating && revision === panelRevision) existing.value = saved;

    if (saveQuota) {
      await adminApi.savePolicy({ scope: 'group', scope_id: saved.id, ...quota });
    }

    if (revision === panelRevision) finish();
    else void load();
  } catch (failure) {
    if (revision !== panelRevision) {
      void load();
      return;
    }
    busy.value = false;
    panelError.value = failureText(failure);
    // A group created before the policy failed is in the table now, and the
    // list should show it rather than wait for the panel to close.
    if (wasCreating && existing.value) void load();
  }
}

async function remove(): Promise<void> {
  const row = existing.value;
  if (!row) return;
  await runRemove(() => adminApi.deleteGroup(row.id), { busy, error: panelError }, finish);
}

async function load(): Promise<void> {
  await runLoad(async () => {
    const [groupsResult, modelsResult] = await Promise.all([adminApi.groups(), adminApi.modelOptions()]);
    groups.value = groupsResult.groups;
    if (existing.value) existing.value = groupsResult.groups.find((entry) => entry.id === existing.value!.id) ?? existing.value;
    policies.value = groupsResult.policies;
    models.value = modelsResult.models;
  }, { error, loaded });
}

onMounted(load);
</script>

<template>
  <Teleport :to="view.actionsHost">
    <button id="addGroup" type="button" class="oa-btn primary" @click="open(null)">{{ t('addGroup') }}</button>
  </Teleport>

  <AdminFailure v-if="error" :message="error" @retry="load" />
  <p v-else-if="!loaded" class="oa-table-empty">{{ t('loading') }}</p>

  <template v-else>
    <OaTable
      id="groupsList"
      :columns="columns"
      :rows="groups"
      :empty="t('noGroups')"
      selectable
      multi
      v-model:selected="bulk.selected.value"
      :row-key="(row) => row.id"
      @select="open($event)"
    >
      <!-- The default mark beside the name it qualifies, rather than alone in a
           column with no heading at the far end of the row. -->
      <template #cell-group="{ row }">
        <span class="oa-cell-with-badge">
          <OaCellStack :title="row.name" :sub="row.description || undefined" />
          <OaBadge v-if="row.is_default">{{ t('defaultBadge') }}</OaBadge>
        </span>
      </template>
      <template #cell-models="{ row }">
        <OaBadge tone="muted">
          {{ row.allow_all_models ? t('allModels') : t('nAllowed', { count: row.model_ids.length }) }}
        </OaBadge>
      </template>
      <template #cell-limits="{ row }">
        <OaBadgeRow>
          <OaBadge v-for="part in limitBadges(policyFor(row.id))" :key="part" tone="muted">
            {{ part }}
          </OaBadge>
        </OaBadgeRow>
      </template>
    </OaTable>
    <OaBulkBar
      :count="bulk.selected.value.length"
      :total="groups.length"
      :busy="bulk.busy.value"
      :error="bulk.error.value"
      deletable
      @all="bulk.selectAll"
      @clear="bulk.clear"
      @delete="bulkRemove"
    />

    <p class="oa-field-hint">{{ t('groupsFooterHint') }}</p>
  </template>

  <OaPanel
    v-if="panelOpen"
    ref="panel"
    :key="panelKey"
    :title="creating ? t('addGroup') : existing!.name"
    :confirm-label="creating ? t('add') : t('save')"
    :destructive-label="existing && !existing.is_default ? t('deleteLabel') : undefined"
    :destructive-confirm="existing && !existing.is_default
      ? tn(existing.members, 'confirmDeleteGroupOne', 'confirmDeleteGroupOther', { name: existing.name })
      : undefined"
    :width="460"
    :busy="busy"
    :error="panelError"
    @close="panelRevision++; panelClosed()"
    @confirm="save"
    @destructive="remove"
  >
    <GroupMembers
      v-if="existing"
      :key="existing.id"
      :group="existing"
      :groups="groups"
      @saved="load"
    />
    <OaTextField
      ref="nameField"
      v-model="form.name"
      :label="t('name')"
      :placeholder="t('groupNamePlaceholder')"
      :max-length="40"
    />
    <OaTextArea
      v-model="form.description"
      :label="t('description')"
      :rows="2"
    />
    <OaSwitchField v-model="form.isDefault" :label="t('isDefault')" :hint="t('isDefaultHint')" />
    <OaNumberField v-model="form.sortOrder" :label="t('sortOrder')" />

    <OaFormSection id="secModelAccess" :title="t('secModelAccess')" />
    <OaSwitchField
      v-model="form.allowAll"
      :label="t('allowAllModels')"
      :hint="t('allowAllModelsHint')"
    />
    <OaTierList
      v-if="!form.allowAll"
      v-model="form.grants"
      :label="t('allowedModels')"
      :hint="t('modelAccessTiersHint')"
      :items="modelItems"
      :empty-text="t('noModelsConfigured')"
    />

    <OaFormSection :title="t('apiKeys')" />
    <OaSwitchField
      v-model="form.apiAccess"
      :label="t('groupApiAccess')"
      :hint="t('groupApiAccessHint')"
    />

    <OaFormSection id="secGroupAbilities" :title="t('secGroupAbilities')" />
    <OaSwitchField
      v-model="form.allowStats"
      :label="t('groupAllowStats')"
      :hint="t('groupAllowStatsHint')"
    />
    <OaSwitchField
      v-model="form.allowDelete"
      :label="t('groupAllowDelete')"
      :hint="t('groupAllowDeleteHint')"
    />
    <OaSwitchField
      v-model="form.allowTerminal"
      :label="t('groupAllowTerminal')"
      :hint="t('groupAllowTerminalHint')"
    />
    <OaSwitchField
      v-model="form.showExpiry"
      :label="t('groupShowExpiry')"
      :hint="t('groupShowExpiryHint')"
    />

    <OaFormSection id="secBilling" :title="t('secBilling')" />
    <OaSelectField
      v-model="form.billingMode"
      :label="t('billingMode')"
      :options="[
        { value: 'quota_then_wallet', label: t('billingQuotaThenWallet') },
        { value: 'wallet_then_quota', label: t('billingWalletThenQuota') },
        { value: 'quota_only', label: t('billingQuotaOnly') },
        { value: 'wallet_only', label: t('billingWalletOnly') },
      ]"
    />
    <OaNumberField
      v-model="form.billingMultiplier"
      :label="t('billingMultiplier')"
      :hint="t('billingMultiplierHint')"
      :min="0.01"
      :max="1000"
      :step="0.05"
    />

    <OaFormSection id="secAllowance" :title="t('secAllowance')" :hint="t('allowanceHint')" />
    <OaNumberField
      v-model="form.rpm"
      :label="t('requestsPerMinute')"
      :placeholder="t('inherit')"
      :min="0"
      :hint="t('inheritHint')"
    />
    <OaNumberField
      v-model="form.tpm"
      :label="t('tokensPerMinute')"
      :placeholder="t('inherit')"
      :min="0"
    />

    <template v-for="kind in WINDOWS" :key="kind">
      <OaFormSection :title="windowLabel(kind)" />
      <OaSwitchField
        v-model="form.windows[kind].override"
        :label="t('overrideWindow', { window: kind })"
      />
      <OaSwitchField
        v-if="form.windows[kind].override"
        v-model="form.windows[kind].enabled"
        :label="t('enforceWindow', { window: windowLabel(kind).toLowerCase() })"
      />
      <OaNumberField
        v-model="form.windows[kind].requests"
        :label="t('limitRequests')"
        :placeholder="t('noLimit')"
        :min="0"
      />
      <OaNumberField
        v-model="form.windows[kind].tokens"
        :label="t('limitTokens')"
        :placeholder="t('noLimit')"
        :min="0"
      />
      <CreditsField v-model="form.windows[kind].credits" />
    </template>
  </OaPanel>
</template>
