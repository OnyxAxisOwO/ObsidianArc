<script setup lang="ts">
// What this account has spent, and on what.
//
// A panel over the chat, like Settings and About, because it is the same kind
// of thing: somewhere you go to look at your own account and come back from.
// The composer's menu keeps its own short version of the allowance — that one
// answers "can I send this", which is a question asked mid-sentence and does
// not want a screen.

import { computed, nextTick, onMounted, ref, watch } from 'vue';
import { useDocumentVisibility, useIntervalFn } from '@vueuse/core';
import { api } from '@/api/client';
import { apiErrorText } from '@/lib/api-error';
import { challengeText } from '@/lib/refusal';
import { fetchUsage, fetchWalletLedger, type UsageSummary, type WalletLedgerEntry } from '@/api/usage';
import OaBonusBars from '@/components/OaBonusBars.vue';
import OaCheckin from '@/components/OaCheckin.vue';
import OaCollapsible from '@/components/OaCollapsible.vue';
import OaIconButton from '@/components/OaIconButton.vue';
import OaMarkdown from '@/components/OaMarkdown.vue';
import OaOverlay from '@/components/OaOverlay.vue';
import OaPanel from '@/components/OaPanel.vue';
import OaStatGrid from '@/components/OaStatGrid.vue';
import OaSwitchField from '@/components/OaSwitchField.vue';
import OaTable from '@/components/OaTable.vue';
import OaTurnstile from '@/components/OaTurnstile.vue';
import OaUsageWindow from '@/components/OaUsageWindow.vue';
import type { Column, PageState } from '@/components/table-types';
import { rememberedPageSize } from '@/lib/page-size';
import type { Stat } from '@/components/stat';
import { celebrate } from '@/composables/useConfetti';
import { t, type StringKey } from '@/composables/useI18n';
import { usePanelExit } from '@/composables/usePanelExit';
import { IconClose, IconLock, IconPlus, IconRefresh } from '@/icons';
import { absoluteTime, compactNumber, localeTag, relativeTime, tokenFigure } from '@/lib/format';
import { cardTitle, formatCardScope } from '@/lib/card-scope';
import { currentPreferences, currentUser, siteInfo, syncPreferences } from '@/stores/session';

interface Totals {
  requests: number;
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens?: number;
  cache_creation_tokens?: number;
  total_tokens: number;
  credits: number;
  cost_micros?: number;
  errors: number;
}

/** One reset somebody was given, and until when they may spend it. */
interface Card {
  id: string;
  name?: string;
  windows?: string[];
  source: 'grant' | 'code';
  expires_at: number;
}

/** One turn, as narrow as the server will describe it. */
interface Turn {
  id: string;
  model_name: string;
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  cache_read_tokens?: number;
  cache_creation_tokens?: number;
  total_tokens: number;
  credits: number;
  cost_micros?: number;
  billing_source?: string;
  /** The provider reported no usage; the tokens were estimated from the text. */
  estimated?: boolean;
  status: 'ok' | 'error' | 'aborted' | 'rejected';
  error_code?: string;
  started_at: number;
  finished_at: number;
}

const panels = usePanelExit();

// The panel re-reads itself while it is open, so a turn finished in another
// tab or an API call arrives on its own rather than at the next visit. The
// figures are aggregates over the ledger and move in steps, so fifteen
// seconds is plenty — unlike the composer's allowance bar, nobody is waiting
// on this screen for permission to send.
// The words for a turn that did not finish cleanly. A turn that went through has
// no word, and its state cell is left blank.
const TURN_STATE_KEYS: Record<Exclude<Turn['status'], 'ok'>, StringKey> = {
  error: 'turn_error',
  aborted: 'turn_aborted',
  rejected: 'turn_rejected',
};

const BILLING_SOURCE_KEYS: Record<string, StringKey> = {
  quota: 'billingSourceQuota',
  wallet: 'billingSourceWallet',
  bonus: 'billingSourceBonus',
};

const WALLET_KIND_KEYS: Record<string, StringKey> = {
  topup: 'walletKindTopup',
  usage: 'walletKindUsage',
  refund: 'walletKindRefund',
  adjust: 'walletKindAdjust',
  commission: 'walletKindCommission',
  coupon: 'walletKindCoupon',
};

const REFRESH_MS = 15000;

const summary = ref<UsageSummary | null>(null);
const allowanceError = ref('');
const totals = ref<Totals | null>(null);
const turns = ref<Turn[]>([]);
const historyError = ref('');
const historyPage = ref<PageState>({ page: 1, pageSize: rememberedPageSize() });
const walletEntries = ref<WalletLedgerEntry[]>([]);
const walletTotal = ref(0);
const walletError = ref('');
const walletPage = ref<PageState>({ page: 1, pageSize: rememberedPageSize() });

const cards = ref<Card[]>([]);
const cardsError = ref('');
const cardFlash = ref('');
const redeemOpen = ref(false);
const redeemCode = ref('');
const redeeming = ref(false);
const redeemInput = ref<HTMLInputElement | null>(null);
const cardsSection = ref<InstanceType<typeof OaCollapsible> | null>(null);
const redeemChallenge = ref(false);
const redeemChallengeError = ref('');
const redeemGuard = ref<InstanceType<typeof OaTurnstile> | null>(null);
const pendingRedeemCode = ref('');
const spending = ref('');
const bonusKey = ref(0);

function afterCheckin(): void {
  bonusKey.value += 1;
  void loadCards();
}

const enforced = computed(() => summary.value?.windows.filter((window) => window.enforced) ?? []);
const unlimited = computed(() => !!summary.value && (summary.value.unlimited || !enforced.value.length));
const showWallet = computed(() => {
  const wallet = summary.value?.wallet;
  if (!wallet) return false;
  const mode = summary.value?.billing_mode;
  return wallet.balance_micros !== 0
    || wallet.reserved_micros !== 0
    || (wallet.total_recharged ?? 0) > 0
    || (wallet.total_spent ?? 0) > 0
    || mode === 'wallet_only'
    || mode === 'quota_then_wallet'
    || mode === 'wallet_then_quota';
});
const groupName = computed(() => currentUser.value?.group_name.trim() ?? '');
const groupDescription = computed(() => currentUser.value?.group_description?.trim() ?? '');
const groupShowExpiry = computed(() => currentUser.value?.group_show_expiry !== false);
const groupExpiryText = computed(() => {
  if (!groupShowExpiry.value) return '';
  const expiresAt = currentUser.value?.group_expires_at ?? 0;
  if (expiresAt > 0) {
    return t('groupExpiryDate', { when: absoluteTime(expiresAt) });
  }
  return t('groupExpiryNever');
});
const autoUseResetCard = computed({
  get: () => currentPreferences.value['auto_use_reset_card'] === true,
  set: (enabled: boolean) => syncPreferences({ auto_use_reset_card: enabled }),
});

const statCards = computed<Stat[]>(() => {
  const value = totals.value;
  if (!value) return [];
  const tokenNote = t('tokensInOut', {
    input: compactNumber(value.input_tokens),
    output: compactNumber(value.output_tokens),
  });
  return [
    {
      label: t('statRequests'),
      value: compactNumber(value.requests),
      note: value.errors ? t('nFailed', { count: value.errors }) : t('allFine'),
    },
    {
      label: t('statTokens'),
      value: compactNumber(value.total_tokens),
      note: value.cache_read_tokens
        ? `${tokenNote} · ${t('cacheHitNote', { count: compactNumber(value.cache_read_tokens) })}`
        : tokenNote,
    },
    {
      label: t('statCredits'),
      value: (() => {
        const cost = value.cost_micros && value.cost_micros > 0 ? value.cost_micros / 1_000_000 : value.credits;
        return cost > 0 && cost < 0.01 ? formatMicro(cost) : compactNumber(cost);
      })(),
    },
  ];
});

function formatMicro(amount: number): string {
  const abs = Math.abs(amount);
  if (abs > 0 && abs < 0.0001) return amount.toFixed(6);
  if (abs > 0 && abs < 0.01) return amount.toFixed(4);
  return (Math.round(amount * 100) / 100).toFixed(2);
}

function turnCostText(row: Turn): string {
  const amount = row.cost_micros && row.cost_micros > 0 ? row.cost_micros / 1_000_000 : row.credits;
  return formatMicro(amount);
}

function turnCacheText(row: Turn): string {
  const hit = row.cache_read_tokens ?? 0;
  const write = row.cache_creation_tokens ?? 0;
  if (hit > 0 && write > 0) return `${compactNumber(hit)} / +${compactNumber(write)}`;
  if (hit > 0) return compactNumber(hit);
  if (write > 0) return `+${compactNumber(write)}`;
  return '—';
}

function billingSourceText(source: string | undefined): string {
  if (!source) return '';
  const key = BILLING_SOURCE_KEYS[source];
  return key ? t(key) : source;
}

function walletKindText(entry: WalletLedgerEntry): string {
  const key = WALLET_KIND_KEYS[entry.kind];
  const base = key ? t(key) : entry.kind;
  return entry.note ? `${base} · ${entry.note}` : base;
}

function formatWalletValue(amount: number): string {
  const abs = Math.abs(amount);
  return abs > 0 && abs < 0.0001 ? amount.toFixed(6) : amount.toFixed(4);
}

function formatWalletDelta(delta: number): string {
  const sign = delta > 0 ? '+' : '';
  return `${sign}${formatWalletValue(delta)}`;
}

const columns = computed<Array<Column<Turn>>>(() => [
  { key: 'model', header: t('colModel'), text: (row) => row.model_name },
  { key: 'when', header: t('colWhen'), text: (row) => relativeTime(row.started_at), secondary: true, width: '110px' },
  { key: 'tokens', header: t('statTokens'), text: (row) => tokenFigure(row.total_tokens, row.estimated), numeric: true, width: '80px' },
  { key: 'cache', header: t('colCache'), text: turnCacheText, numeric: true, secondary: true, width: '80px' },
  {
    key: 'credits',
    header: t('statCredits'),
    text: turnCostText,
    numeric: true,
    width: '80px',
  },
  {
    key: 'source',
    header: t('colBillingSource'),
    text: (row) => billingSourceText(row.billing_source),
    secondary: true,
    width: '72px',
  },
  {
    key: 'state',
    header: t('colState'),
    text: (row) => (row.status === 'ok' ? '' : t(TURN_STATE_KEYS[row.status])),
    width: '80px',
  },
]);

const walletColumns = computed<Array<Column<WalletLedgerEntry>>>(() => [
  { key: 'kind', header: t('colKind'), text: walletKindText },
  { key: 'amount', header: t('colAmount'), text: (row) => formatWalletDelta(row.delta), numeric: true, width: '92px' },
  { key: 'balance', header: t('colBalance'), text: (row) => formatWalletValue(row.balance), numeric: true, width: '88px' },
  { key: 'when', header: t('colWhen'), text: (row) => relativeTime(row.created_at), secondary: true, width: '100px' },
]);

function expiry(at: number): string {
  return new Date(at).toLocaleString(localeTag(), {
    month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit',
  });
}

function expiryDay(at: number): string {
  return new Date(at).toLocaleDateString(localeTag(), { month: 'numeric', day: 'numeric' });
}

function cardSubtitle(stack: CardStack): string {
  const card = stack.first;
  const expiryText = stack.count > 1
    ? t('cardExpires', { when: expiryDay(card.expires_at) })
    : t('cardExpires', { when: expiry(card.expires_at) });
  const scope = formatCardScope(card);

  if (card.name && card.name.trim() && card.name.trim() !== scope) {
    return `${scope} · ${expiryText}`;
  }
  return expiryText;
}

/** A day's worth of matching cards, as one row. */
interface CardStack {
  key: string;
  count: number;
  /** The one a press spends: the soonest to expire, as the server would pick. */
  first: Card;
}

/**
 * Cards with the same name and reset windows that run out on the same day,
 * stacked into one row.
 */
const cardStacks = computed<CardStack[]>(() => {
  const byGroup = new Map<string, CardStack>();
  for (const card of cards.value) {
    const wins = (card.windows ?? []).filter((w) => w && w !== 'full');
    const winsKey = wins.slice().sort().join(',');
    const dayKey = new Date(card.expires_at).toDateString();
    const key = `${card.name ?? ''}::${winsKey}::${dayKey}`;
    const stack = byGroup.get(key);
    if (!stack) {
      byGroup.set(key, { key, count: 1, first: card });
      continue;
    }
    stack.count += 1;
    if (card.expires_at < stack.first.expires_at) stack.first = card;
  }
  return [...byGroup.values()].sort((a, b) => a.first.expires_at - b.first.expires_at);
});

const cardsLeft = computed(() => cards.value.length);

// Each list on this screen is written by the read on open, the refresh button,
// the periodic refresh and, for the cards, the read after a spend or a
// redemption. A read asked for earlier can arrive after a later one, so each
// list keeps a ticket and only its newest read may write it — otherwise a
// spent card comes back, or a slow tick paints older figures over newer ones,
// until the next tick.
//
// `quiet` is the periodic refresh: a failure leaves what is on screen, because
// the last good figures are a better answer than an error where they were.
// Success clears the error either way, so a panel that opened while the server
// was unreachable recovers on its own.
let allowanceTicket = 0;
let historyTicket = 0;
let cardsTicket = 0;
let walletTicket = 0;

async function loadWalletLedger(quiet = false): Promise<void> {
  const mine = ++walletTicket;
  try {
    const { page, pageSize } = walletPage.value;
    let payload = await fetchWalletLedger(pageSize, (page - 1) * pageSize);
    if (mine !== walletTicket) return;
    const maxPage = Math.max(1, Math.ceil(payload.total / pageSize));
    if (page > maxPage) {
      walletPage.value = { page: maxPage, pageSize };
      payload = await fetchWalletLedger(pageSize, (maxPage - 1) * pageSize);
      if (mine !== walletTicket) return;
    }
    walletEntries.value = payload.entries;
    walletTotal.value = payload.total;
    walletError.value = '';
  } catch (error) {
    if (mine !== walletTicket || quiet) return;
    walletError.value = apiErrorText(error, 'usageUnavailable');
  }
}

async function loadAllowance(quiet = false): Promise<void> {
  const mine = ++allowanceTicket;
  try {
    const next = await fetchUsage();
    if (mine !== allowanceTicket) return;
    summary.value = next;
    allowanceError.value = '';
    if (showWallet.value) await loadWalletLedger(quiet);
  } catch {
    if (mine !== allowanceTicket || quiet) return;
    allowanceError.value = t('usageUnavailable');
  }
}

const refreshingAllowance = ref(false);

// The button refreshes the screen, not the bars it sits above. Somebody who
// presses it has just spent something and wants to see it land; leaving the
// totals and the turn list at the figure they opened with made the refresh
// look like it had done nothing.
async function refreshAllowance(): Promise<void> {
  if (refreshingAllowance.value) return;
  refreshingAllowance.value = true;
  try {
    bonusKey.value += 1;
    await Promise.all([loadAllowance(), loadHistory(), loadCards()]);
  } finally {
    refreshingAllowance.value = false;
  }
}

async function fetchHistory(): Promise<{ totals: Totals; turns: Turn[] }> {
  const { page, pageSize } = historyPage.value;
  return api.get<{ totals: Totals; turns: Turn[] }>(`/api/usage/me/history?limit=${pageSize}&offset=${(page - 1) * pageSize}`);
}

async function loadHistory(quiet = false): Promise<void> {
  const mine = ++historyTicket;
  try {
    const payload = await fetchHistory();
    if (mine !== historyTicket) return;
    totals.value = payload.totals;
    turns.value = payload.turns;
    historyError.value = '';
  } catch (error) {
    if (mine !== historyTicket || quiet) return;
    historyError.value = apiErrorText(error, 'usageUnavailable');
  }
}

async function fetchCards(): Promise<{ cards: Card[] }> {
  return api.get<{ cards: Card[] }>('/api/usage/cards');
}

async function loadCards(quiet = false): Promise<void> {
  const mine = ++cardsTicket;
  if (!quiet) cardsError.value = '';
  try {
    const payload = await fetchCards();
    if (mine !== cardsTicket) return;
    cards.value = payload.cards;
    cardsError.value = '';
  } catch {
    if (mine !== cardsTicket || quiet) return;
    cardsError.value = t('usageUnavailable');
  }
}

function refreshQuietly(): void {
  bonusKey.value += 1;
  void loadAllowance(true);
  void loadHistory(true);
  void loadCards(true);
}

async function submitRedemption(code: string, turnstile = ''): Promise<void> {
  redeeming.value = true;
  try {
    await api.post<{ card: Card }>('/api/usage/redeem', {
      code,
      ...(turnstile ? { turnstile } : {}),
    });
    redeemCode.value = '';
    redeemOpen.value = false;
    redeemChallenge.value = false;
    cardFlash.value = t('redeemed');
    await loadCards();
  } catch (error) {
    const challenge = challengeText(error);
    if (turnstile && challenge) {
      redeemChallengeError.value = challenge;
      redeemGuard.value?.reset();
    } else {
      redeemChallenge.value = false;
      cardFlash.value = apiErrorText(error);
    }
  } finally {
    redeeming.value = false;
  }
}

function redeem(): void {
  const code = redeemCode.value.trim();
  if (!code || redeeming.value) return;
  cardFlash.value = '';
  if (siteInfo.value.turnstile_on_redeem) {
    pendingRedeemCode.value = code;
    redeemChallengeError.value = '';
    redeemChallenge.value = true;
    return;
  }
  void submitRedemption(code);
}

async function completeRedeemChallenge(): Promise<void> {
  const token = redeemGuard.value?.token() ?? '';
  if (!token || redeeming.value) return;
  redeemChallengeError.value = '';
  await submitRedemption(pendingRedeemCode.value, token);
}

function cancelRedeemChallenge(): void {
  redeemChallenge.value = false;
  redeemChallengeError.value = '';
  pendingRedeemCode.value = '';
}

async function spend(card: Card): Promise<void> {
  spending.value = card.id;
  try {
    await api.post<void>(`/api/usage/cards/${encodeURIComponent(card.id)}/use`, {});
    cardFlash.value = t('cardUsed');
    celebrate();
    // The whole screen, not just this list: the bars above are the reason
    // somebody spent it, and leaving them at yesterday's figure would make
    // the card look like it did nothing.
    await Promise.all([loadAllowance(), loadCards(), loadHistory()]);
  } catch (error) {
    cardFlash.value = apiErrorText(error);
  } finally {
    spending.value = '';
  }
}

function toggleRedeem(): void {
  redeemOpen.value = !redeemOpen.value;
  if (!redeemOpen.value) return;
  // The field is inside the section, which the reader may have folded: open it
  // for now, without changing what they chose to keep.
  cardsSection.value?.reveal();
  void nextTick(() => redeemInput.value?.focus());
}

onMounted(() => {
  // Separate requests rather than one endpoint returning everything: the
  // allowance is already served, cached and read by the composer each time its
  // menu opens, and folding a page of history into that path would make every
  // menu open carry fifty rows nobody opened it for.
  void loadAllowance();
  void loadHistory();
  void loadCards();
});

// Not while the tab is hidden — four requests every fifteen seconds for a
// panel nobody is looking at — and at once when it is shown again, the rule
// the backoffice's own live pages already keep.
const visibility = useDocumentVisibility();
useIntervalFn(() => {
  if (visibility.value !== 'hidden') refreshQuietly();
}, REFRESH_MS);
watch(visibility, (now, was) => {
  if (now === 'visible' && was === 'hidden') refreshQuietly();
});
</script>

<template>
  <OaPanel
    :title="t('navUsage')"
    :footer="false"
    :width="460"
    @close="panels.close('push')"
  >
    <section v-if="groupName" class="oa-usage-group">
      <h1 class="oa-usage-group-name">{{ groupName }}</h1>
      <!-- Group copy is operator-authored, so it uses the same node-building
           renderer and XSS boundary as announcements and model output. -->
      <OaMarkdown
        v-if="groupDescription"
        class="ai-answer oa-usage-group-description"
        :text="groupDescription"
      />
      <p v-if="groupShowExpiry && groupExpiryText" class="oa-usage-group-expiry">
        {{ groupExpiryText }}
      </p>
    </section>

    <OaCollapsible id="usage-allowance" :title="t('secAllowance')">
      <template #actions>
        <OaIconButton
          class="oa-icon-btn"
          :label="t('refresh')"
          :disabled="refreshingAllowance"
          @click="refreshAllowance"
        >
          <IconRefresh :size="14" :class="{ 'is-refreshing': refreshingAllowance }" />
        </OaIconButton>
      </template>
      <div class="oa-usage-list">
        <p v-if="allowanceError" class="oa-field-hint">{{ allowanceError }}</p>
        <p v-else-if="showWallet && summary?.wallet" class="oa-usage-reset">
          {{ t('walletBalance') }}: {{ summary.wallet.available.toFixed(4) }}
          <template v-if="summary.wallet.reserved_micros > 0">
            · {{ t('walletReserved') }}: {{ (summary.wallet.reserved_micros / 1_000_000).toFixed(4) }}
          </template>
        </p>
        <span v-if="!allowanceError && unlimited" class="oa-usage-reset">{{ t('quotaUnlimited') }}</span>
        <!-- The large form here, the compact one in the composer: this screen is
             where somebody has come to look at exactly this, and a 4px hairline
             is what you draw when the reader is halfway through a sentence. -->
        <OaUsageWindow
          v-for="window in enforced"
          :key="window.kind"
          :window="window"
          :display="summary?.display ?? 'absolute'"
          size="large"
        />
      </div>
    </OaCollapsible>

    <OaBonusBars :refresh-key="bonusKey" />
    <!-- A check-in can hand out cards and bonus, so it tells the two above and
         below it to read again. -->
    <OaCheckin @changed="afterCheckin" />

    <OaCollapsible id="usage-cards" ref="cardsSection" :title="t('secCards')">
      <!-- The total beside the name, because "how many do I have" is the
           question this section is opened with and the list below only
           answered it by counting. -->
      <template #meta>
        <span v-if="cardsLeft" class="oa-card-total">{{ t('cardsHeldCount', { count: cardsLeft }) }}</span>
      </template>
      <!-- The plus is beside the heading rather than under the list, because
           it is the thing to reach for when the list is empty — which is when
           somebody with a code in their hand is looking at this screen. -->
      <template #actions>
        <OaIconButton class="oa-icon-btn" :label="t('redeemAdd')" @click="toggleRedeem">
          <IconPlus :size="15" />
        </OaIconButton>
      </template>

      <div class="oa-redeem-row oa-input-row" :hidden="!redeemOpen">
        <input
          ref="redeemInput"
          v-model="redeemCode"
          type="text"
          spellcheck="false"
          :placeholder="t('redeemPlaceholder')"
          @keydown.enter.prevent="redeem"
        >
        <button type="button" class="oa-btn" :disabled="redeeming" @click="redeem">
          {{ t('redeemAction') }}
        </button>
      </div>

      <p class="oa-field-hint">{{ cardFlash }}</p>

      <div class="oa-card-list">
        <p v-if="cardsError" class="oa-field-hint">{{ cardsError }}</p>
        <p v-else-if="!cards.length" class="oa-field-hint">{{ t('cardNone') }}</p>
        <template v-else>
          <div v-for="stack in cardStacks" :key="stack.key" class="oa-card-row">
            <div>
              <span class="oa-card-title">
                {{ cardTitle(stack.first) }}
                <!-- Only when there is more than one. "× 1" is noise on the
                     row it was added to make legible. -->
                <em v-if="stack.count > 1" class="oa-card-times">&times; {{ stack.count }}</em>
              </span>
              <!-- A stack spans a day, so it is dated to the day. A lone card
                   keeps its time: that is the one somebody is deciding whether
                   to spend before it runs out this evening. -->
              <span class="oa-card-sub">{{ cardSubtitle(stack) }}</span>
            </div>
            <span class="oa-header-spacer" />
            <button
              type="button"
              class="oa-btn"
              :disabled="spending === stack.first.id"
              @click="spend(stack.first)"
            >{{ t('cardUse') }}</button>
          </div>
        </template>
      </div>

      <OaSwitchField
        v-model="autoUseResetCard"
        :label="t('autoUseResetCard')"
        :hint="t('autoUseResetCardHint')"
      />
    </OaCollapsible>

    <OaCollapsible v-if="showWallet" id="usage-wallet" :title="t('secWalletLedger')">
      <p v-if="walletError" class="oa-field-hint">{{ walletError }}</p>
      <OaTable
        v-else
        :columns="walletColumns"
        :rows="walletEntries"
        :pagination="{ ...walletPage, total: walletTotal }"
        @page="(next) => { walletPage = next; loadWalletLedger(); }"
        :empty="t('walletLedgerEmpty')"
      />
    </OaCollapsible>

    <OaCollapsible id="usage-totals" :title="t('secTotals')">
      <OaStatGrid :stats="statCards" />
    </OaCollapsible>

    <OaCollapsible id="usage-history" :title="t('secRecentTurns')">
      <p v-if="historyError" class="oa-field-hint">{{ historyError }}</p>
      <OaTable
        v-else
        :columns="columns"
        :rows="turns"
        :pagination="{ ...historyPage, total: totals?.requests ?? 0 }"
        @page="(next) => { historyPage = next; loadHistory(); }"
        :empty="t('noTurnsYet')"
        :muted="(row) => row.status !== 'ok'"
      />
    </OaCollapsible>
  </OaPanel>

  <OaOverlay
    v-if="redeemChallenge"
    v-slot="{ close }"
    overlay-class="oa-modal-overlay"
    :label="t('redeemChallengeTitle')"
    :dismissible="!redeeming"
    @close="cancelRedeemChallenge"
  >
    <div class="oa-auth-card oa-modal-card">
      <OaIconButton class="oa-icon-btn oa-modal-close" :label="t('close')" @click="close">
        <IconClose :size="16" />
      </OaIconButton>

      <div class="oa-auth-brand">
        <span class="oa-auth-mark"><IconLock :size="15" /></span>
        <span>{{ siteInfo.name }}</span>
      </div>
      <h1 class="oa-auth-title">{{ t('redeemChallengeTitle') }}</h1>
      <p class="oa-auth-sub">{{ t('redeemChallengeBody') }}</p>

      <div class="oa-auth-form">
        <OaTurnstile
          ref="redeemGuard"
          :site-key="siteInfo.turnstile_site_key ?? ''"
          @solved="completeRedeemChallenge"
        />
        <p v-if="redeemChallengeError" class="oa-auth-error" role="alert">
          {{ redeemChallengeError }}
        </p>
      </div>
    </div>
  </OaOverlay>
</template>
