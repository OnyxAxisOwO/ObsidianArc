// The administrative API, typed.
//
// Kept apart from the rest of the client so the shape of what an
// administrator can do is one file. Provider and service keys go one way: a
// request body may carry a new one, and the server answers with a flag or a
// masked hint, so no response type on these pages can hold a key.

import {
  api,
  ApiError,
  fetchApi,
  noteBackofficeRefusal,
  noteSessionEnded,
  type RequestOptions,
} from '../api/client';
import { readSSE } from '../api/sse';
import type { Account, Role, AccountStatus } from '../api/auth';
import type { Announcement, DisplayMode } from '../api/announcements';
import type { Conversation, Message } from '../api/chat';
import type {
  Feedback, FeedbackKind, FeedbackPriority, FeedbackReply, FeedbackStatus, FeedbackThread,
} from '../api/feedback';
import type { ApiKey } from '../api/keys';
import type { SiteBackground } from '../theme/theme';
import type { UsageDisplay, UsageSummary, UsageWindow } from '../api/usage';
import { t } from '../composables/useI18n';

// Re-exported so an admin screen imports one module, the way every other
// shape on this surface already does.
export type { ApiKey };

/** A device session as an operator sees an account's list of them. Unlike
 *  `DeviceSession`, which is an account's own screen, there is no "current"
 *  flag: nothing about the operator's own browser belongs in somebody else's
 *  device list. */
export interface AdminSession {
  id: string;
  created_at: number;
  last_seen_at: number;
  ip: string;
  user_agent: string;
}

export type ProviderKind = 'openai' | 'anthropic';
export type ReasoningStyle = 'auto' | 'none' | 'anthropic' | 'openai_effort' | 'openrouter' | 'qwen';

export type KeyRotation = 'sequential' | 'random';

export interface Provider {
  id: string;
  name: string;
  kind: ProviderKind;
  base_url: string;
  allow_insecure: boolean;
  api_key_hint: string;
  /** One per stored key, in the order they are taken. */
  api_key_hints: string[];
  key_revision: number;
  key_rotation: KeyRotation;
  headers: Record<string, string>;
  anthropic_version: string;
  reasoning_style: ReasoningStyle;
  timeout_seconds: number;
  enabled: boolean;
  sort_order: number;
  model_count: number;
  created_at: number;
  updated_at: number;
}

/** One named amount of thinking a model offers. See ReasoningTier in Go. */
export interface ReasoningTier {
  /** Sent to the endpoint as reasoning_effort, and remembered by the account. */
  id: string;
  /** Shown to the reader as written: administrator's words, not the dictionary's. */
  name: string;
  /** Anthropic thinking tokens. Zero derives it from the id. */
  budget: number;
}

export interface RedemptionCode {
  id: string;
  code: string;
  name?: string;
  windows?: string[];
  cards: number;
  claimed: number;
  card_days: number;
  expires_at: number;
  note: string;
  created_at: number;
}

export interface CodeRedemption {
  user_id: string;
  username: string;
  nickname: string;
  redeemed_at: number;
}

type InviteStatus = 'active' | 'used_up' | 'expired' | 'revoked';

/** What a code is for. Independent of `owner_id`, which only ever tells "an
 *  account's own" (personal) from "nobody's" (batch and partner are both
 *  `owner_id: ''`) — only `kind` tells those last two apart. */
type InviteKind = 'batch' | 'partner' | 'personal';

/** One code — a batch entry, a partner's named link, or a personal one an
 *  account carries. */
export interface InviteCode {
  id: string;
  code: string;
  owner_id: string;
  owner_username: string;
  owner_nickname: string;
  kind: InviteKind;
  /** The partner's name. Set only for a partner code. */
  name: string;
  /** Whether an account that already exists may also claim this code,
   *  on top of whoever registers through it. */
  allow_existing: boolean;
  group_id: string;
  group_name: string;
  /** The fixed length when group_days_max is 0, otherwise the range's floor. */
  group_days: number;
  /** 0 means fixed — group_days is the whole answer. */
  group_days_max: number;
  /** 0 means unlimited. */
  max_uses: number;
  uses: number;
  expires_at: number;
  revoked_at: number;
  note: string;
  created_by: string;
  created_at: number;
  status: InviteStatus;
  /** How many invite_claims rows name this code — an existing account
   *  having claimed it, distinct from `uses`, which counts registrations. */
  claims: number;
}

export interface InviteUse {
  user_id: string;
  username: string;
  nickname: string;
  /** What this particular signup was granted — a code's range differs per use. */
  group_days: number;
  created_at: number;
  rewarded_at: number;
  reward_cards: number;
  /** 'same_ip' | 'limit' | 'disabled' | '' (rewarded, or nothing to reward). */
  reward_skipped: string;
  /** 'register' for a new account seated by this code, 'claim' for an
   *  existing account that redeemed it instead. */
  via: 'register' | 'claim';
}

interface InviteTopInviter {
  user_id: string;
  username: string;
  nickname: string;
  invites: number;
  rewarded: number;
}

/** One row of the partner leaderboard `InviteStats.partners` returns. */
interface InvitePartnerStat {
  id: string;
  code: string;
  name: string;
  registrations: number;
  claims: number;
}

export interface InviteStats {
  active: number;
  uses_total: number;
  uses_7d: number;
  top_inviters: InviteTopInviter[];
  partners: InvitePartnerStat[];
}

interface GroupModelGrant {
  model_id: string;
  access: 'use' | 'view';
}

interface ModelGroupGrant {
  group_id: string;
  access: 'use' | 'view';
}

/** A bonus bar: the rules; what accounts hold in it is grants. */
export interface BonusBarRow {
  id: string;
  name: string;
  description: string;
  kind: 'bonus' | 'reserve' | 'shared';
  toggle_mode: 'user' | 'on' | 'off' | 'only';
  default_on: boolean;
  show_total: boolean;
  model_ids: string[];
  default_expires_at: number;
  active: boolean;
  created_at: number;
  /** For a pool, its balance; for every other bar, what was granted in it. */
  granted: number;
  used: number;
  /** For a pool, how many accounts drew on it today. */
  holders: number;
  /** A shared pool's balance and rules; absent on every other kind. */
  pool?: BonusPool;
}

interface BonusPool {
  amount: number;
  used: number;
  reset_period: '' | 'day' | 'week' | 'month';
  reset_amount: number;
  period_start: number;
  /** Zero is no limit. */
  per_user_daily: number;
}

export interface BonusGrantRow {
  id: string;
  bar_id: string;
  user_id: string;
  username: string;
  amount: number;
  used: number;
  expires_at: number;
  source: string;
  note: string;
  created_at: number;
}

interface BonusGrantBody {
  all?: boolean;
  group_id?: string;
  usernames?: string[];
  amount: number;
  days?: number;
  note?: string;
}

export interface CheckinRewardBody {
  kind: '' | 'bonus' | 'card';
  bar_id?: string;
  amount?: number;
  valid_days?: number;
  name?: string;
  windows?: string[];
  cards?: number;
}

export interface CheckinRuleBody {
  id: string;
  title: string;
  basis: 'streak' | 'month';
  days: number;
  reward: CheckinRewardBody;
}

export interface CheckinSettings {
  enabled: boolean;
  timezone: string;
  daily: CheckinRewardBody;
  rules: CheckinRuleBody[];
}

export type PricingMode = 'legacy' | 'per_million';
export type TierMode = 'flat' | 'progressive';
export type BillingMode = 'quota_only' | 'wallet_only' | 'quota_then_wallet' | 'wallet_then_quota';

export interface PricingTier {
  up_to_tokens: number;
  input_price_per_m: number;
  output_price_per_m: number;
  thinking_price_per_m: number;
  cache_read_price_per_m: number;
  cache_write_price_per_m: number;
  cache_write_1h_price_per_m: number;
  multiplier?: number;
}

export interface WalletSnapshot {
  user_id: string;
  balance_micros: number;
  reserved_micros: number;
  available_micros: number;
  total_recharged: number;
  total_spent: number;
  balance: number;
  available: number;
  updated_at: number;
}

export interface WalletLedgerEntry {
  id: string;
  delta_micros: number;
  delta: number;
  balance_after: number;
  balance: number;
  kind: string;
  note?: string;
  created_at: number;
}

export interface AdminModel {
  id: string;
  provider_id: string;
  provider_name: string;
  provider_kind: ProviderKind;
  model_id: string;
  api_name: string;
  system_prompt: string;
  auto_disabled: boolean;
  display_name: string;
  description: string;
  avatar: string;
  enabled: boolean;
  hidden: boolean;
  sort_order: number;

  // Where a request for this model actually goes, and which reasoning flag it
  // wants. Administrative only: the model list a user is served carries
  // neither, so a route leaves no trace anywhere they can see.
  route_to_id: string;
  reasoning_style: ReasoningStyle | '';
  /** Empty means the three the client has built in. */
  reasoning_tiers: ReasoningTier[];

  group_grants?: ModelGroupGrant[];

  supports_reasoning: boolean;
  supports_images: boolean;
  supports_vision: boolean;
  supports_streaming: boolean;
  supports_system_prompt: boolean;
  supports_tools: boolean;
  supports_image_gen: boolean;
  supports_chat_image_gen: boolean;
  supports_tts: boolean;
  supports_asr: boolean;
  emulate_tools: boolean;
  request_override?: string;
  context_window: number;
  max_output_tokens: number;

  request_weight: number;
  input_token_weight: number;
  output_token_weight: number;
  reasoning_token_weight: number;

  pricing_mode?: PricingMode;
  input_price_per_m?: number;
  output_price_per_m?: number;
  thinking_price_per_m?: number;
  cache_read_price_per_m?: number;
  cache_write_price_per_m?: number;
  cache_write_1h_price_per_m?: number;
  request_price?: number;
  price_multiplier?: number;
  pricing_tier_mode?: TierMode;
  pricing_tiers?: PricingTier[];
  enable_prompt_cache?: boolean;
}

export interface Group {
  id: string;
  name: string;
  description: string;
  is_default: boolean;
  allow_all_models: boolean;
  api_access: boolean;
  allow_stats: boolean;
  allow_delete_conversations: boolean;
  allow_terminal: boolean;
  show_expiry: boolean;
  billing_mode?: BillingMode;
  billing_multiplier?: number;
  sort_order: number;
  members: number;
  model_ids: string[];
  model_grants?: GroupModelGrant[];
  created_at: number;
  updated_at: number;
}

export type QuotaWindowKind = '5h' | '1w' | '1m';

export interface QuotaLimits {
  enabled: boolean | null;
  requests: number | null;
  tokens: number | null;
  credits: number | null;
}

export interface QuotaPolicy {
  id: string;
  scope: 'global' | 'group' | 'user';
  scope_id: string;
  rpm: number | null;
  tpm: number | null;
  windows: Record<QuotaWindowKind, QuotaLimits>;
  updated_at: number;
}

export interface UsageTotals {
  requests: number;
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  total_tokens: number;
  credits: number;
  errors: number;
  /** Distinct accounts behind the rows: on a model's row, how widely it is used. */
  users: number;
  /** Distinct models behind the rows: on an account's row, how many it moves between. */
  models: number;
  /** Summed, never averaged on the server: divide by requests for the mean. */
  duration_ms: number;
}

export interface UsageBreakdown extends UsageTotals {
  key: string;
  label: string;
  /** The provider under a model, the handle under an account's nickname. */
  detail?: string;
  last_at: number;
}

/** One account's allowance windows, for the overview of everyone's. */
export interface AllowanceRow {
  id: string;
  username: string;
  nickname: string;
  group_id: string;
  last_active_at: number;
  /** The fullest enforced window, 0-1; null where nothing constrains the account. */
  pressure: number | null;
  unlimited: boolean;
  windows: UsageWindow[];
}

export interface AllowanceList {
  rows: AllowanceRow[];
  /** The real number of accounts behind the list (with a state filter past the cap, only those loaded). */
  total: number;
  /** How many rows the paging can reach; below total when capped. */
  listed: number;
  /** How many accounts the ranking was built from; the most that can be listed when capped. */
  loaded: number;
  /** True when the instance has more accounts than the server loads, so rows and counts are partial. */
  capped: boolean;
  display: UsageDisplay;
  /** How many accounts are at 80% or more of a window, and how many at all of it. */
  low: number;
  exhausted: number;
}

export interface UsagePoint extends UsageTotals {
  at: number;
}

/** One hour of one weekday, on the reader's clock. 0 is Sunday. */
export interface UsageSlot {
  weekday: number;
  hour: number;
  requests: number;
  total_tokens: number;
}

export interface UsageCell extends UsageTotals {
  row: string;
  col: string;
}

/** The account-by-model grid: the keys it was counted for, and the cells. */
export interface UsageMatrix {
  rows: string[];
  cols: string[];
  cells: UsageCell[];
}

/** What the usage page reads in one request. */
export interface UsageReport {
  totals: UsageTotals;
  /** The same span immediately before; null for "all time", which has no before. */
  previous: UsageTotals | null;
  by_model: UsageBreakdown[];
  by_provider: UsageBreakdown[];
  by_user: UsageBreakdown[];
  by_group: UsageBreakdown[];
  by_status: UsageBreakdown[];
  series: UsagePoint[];
  bucket_ms: number;
  heatmap: UsageSlot[];
  matrix: UsageMatrix;
  current_rpm?: number;
}

type UsageDimension = 'model' | 'provider' | 'user' | 'group' | 'status';

export interface UsageRecord {
  id: string;
  user_id: string;
  username: string;
  nickname?: string;
  model_name: string;
  provider_name: string;
  conversation_id: string;
  input_tokens: number;
  output_tokens: number;
  reasoning_tokens: number;
  total_tokens: number;
  credits: number;
  /** The provider reported no usage; the tokens were estimated from the text. */
  estimated?: boolean;
  status: 'ok' | 'error' | 'aborted' | 'rejected';
  error_code: string;
  started_at: number;
  duration_ms: number;
}

export interface Dashboard {
  counts: {
    users: number;
    active_users: number;
    providers: number;
    enabled_providers: number;
    models: number;
    enabled_models: number;
  };
  /** Only these fields: the dashboard grant does not cover an account's address or signup details. */
  newest_users: Pick<Account, 'id' | 'username' | 'nickname' | 'created_at'>[];
  last_24h: UsageTotals;
  /** The 24 hours before those, so each figure can say which way it moved. */
  prev_24h: UsageTotals;
  last_7d: UsageTotals;
  top_models: UsageBreakdown[];
  top_users: UsageBreakdown[];
  series: UsagePoint[];
  bucket_ms: number;
  heatmap: UsageSlot[];
  recent: UsageRecord[];
}

export interface Meta {
  provider_kinds: ProviderKind[];
  reasoning_styles: ReasoningStyle[];
}

/** A problem with this instance worth a super administrator's attention. */
interface UpdateNotice {
  kind: 'cloudflare_unclaimed';
}

/** What the backoffice knows about the running build; see internal/admin/update.go. */
export interface UpdateStatus {
  current: string;
  /** Empty when the release feed could not be asked, or the check is off. */
  latest: string;
  update_available: boolean;
  name: string;
  /** The release's Markdown body, shown as written. */
  notes: string;
  url: string;
  published_at: string;
  check_disabled: boolean;
  notices: UpdateNotice[];
}

// The reader's client already describes this shape, and one row of JSON
// should not have two declarations that can drift apart.
export type { Announcement, DisplayMode };
export type { Feedback, FeedbackKind, FeedbackPriority, FeedbackReply, FeedbackStatus, FeedbackThread };

/**
 * The count block above the operator's feedback list.
 *
 * Answered alongside the page rather than by a second endpoint: it is four
 * numbers over the same table the list has just been read from, and a
 * summary that can disagree with the list under it is worse than no summary.
 */
export interface FeedbackSummary {
  total: number;
  open: number;
  bugs: number;
  ideas: number;
  high_open: number;
  /** Threads whose last word is the reader's, and so are owed an answer. */
  awaiting: number;
}

// --- reads ---------------------------------------------------------------------

/** What the retention policy is currently holding on to. */
export interface HeldAttachments {
  held: number;
  bytes: number;
}

/** One answered request, as the log recorded it. */
export interface LogEntry {
  id: string;
  at: number;
  method: string;
  path: string;
  status: number;
  duration_ms: number;
  bytes: number;
  user_id?: string;
  username?: string;
  channel?: string;
  ip?: string;
  user_agent?: string;
  request_id?: string;
  model_id?: string;
  model_name?: string;
  error_code?: string;
}

export interface LogOption {
  value: string;
  label: string;
  count: number;
}

/** One action an administrator took, as the audit trail recorded it. */
export interface AuditEntry {
  id: string;
  at: number;
  actor_id: string;
  actor_username: string;
  actor_role: string;
  method: string;
  /** The route pattern, `/api/admin/users/{id}`; `path` is what was asked for. */
  route: string;
  path: string;
  target_id: string;
  target_label: string;
  status: number;
  duration_ms: number;
  /** `web`, `console:web` or `console:ssh`. */
  via: string;
  ip: string;
  user_agent: string;
  /** Only on a single entry: the masked request body, and what moved. */
  request?: string;
  changes?: AuditChange[];
}

interface AuditChange {
  field: string;
  from: string;
  to: string;
  secret?: boolean;
}

export interface AuditFacets {
  actors: LogOption[];
  /** `value` is the method and the route together, as the `action` filter takes it. */
  routes: LogOption[];
  total: number;
  failed: number;
  retention_days: number;
}

/** One access decision, kept separately from the request log. */
export interface SecurityEvent {
  id: string;
  at: number;
  event: 'signup_review' | 'api_restriction' | 'api_restriction_lifted' | 'chat_challenge' | string;
  severity: 'info' | 'warning' | 'danger';
  user_id?: string;
  username?: string;
  actor_id?: string;
  actor_username?: string;
  ip?: string;
  source?: string;
  decision?: string;
  reason?: string;
}

/** How far the instance is from the two-step policy it wants. */
export interface TwoFactorAdoption {
  policy: 'optional' | 'backoffice' | 'admins' | 'everyone';
  accounts: number;
  enabled: number;
  admins: number;
  admins_enabled: number;
  /** At most fifty, by username: the administrators a stricter policy would
   *  stop at the door. */
  admins_without: { id: string; username: string; nickname: string }[];
  remember_days: number;
  /** The name an app files the entry under when no issuer is set. */
  issuer_fallback: string;
  available: boolean;
}

/** The values actually present in the log, so the filters offer what exists. */
export interface LogFacets {
  users: LogOption[];
  models: LogOption[];
  error_codes: LogOption[];
  statuses: LogOption[];
  total: number;
  /** Entries lost to a full buffer since boot: a gap the screen admits to. */
  dropped: number;
  oldest: number;
}

/**
 * How a breakdown is ranked. Several defensible answers to "the most"; `users`
 * is the one that asks how popular something is rather than how busy.
 */
type UsageMetric = 'requests' | 'tokens' | 'credits' | 'users';

/**
 * The reader's distance from UTC in minutes east, which is what the server
 * aligns a day to. Asked each time rather than once, so a laptop that crossed
 * a time zone since the page opened draws its days where the reader now is.
 */
export function zoneQuery(): string {
  return `tz=${-new Date().getTimezoneOffset()}`;
}

export interface UserStorage {
  user_id: string;
  name: string;
  count: number;
  bytes: number;
}

export interface Resources {
  storage: {
    held_bytes: number;
    held_count: number;
    discarded_count: number;
    by_user: UserStorage[];
  };
  memory: {
    heap_bytes: number;
    heap_sys_bytes: number;
    sys_bytes: number;
    gc_count: number;
    gc_pause_ms: number;
    goroutines: number;
  };
  // percent, window_sec and process_sec are absent where the platform has no
  // answer, and percent is absent on the first read of a process: a rate
  // needs two samples and there has only been one.
  cpu: {
    cores: number;
    gomaxprocs: number;
    process_sec?: number;
    percent?: number;
    window_sec?: number;
  };
  sampled_at: number;
}

/** One model's liveness, as the backoffice reads it. */
export interface ModelHealth {
  model_id: string;
  name: string;
  provider: string;
  enabled: boolean;
  /** True when the system turned it off, which is the only kind it turns on. */
  auto_disabled: boolean;
  status: {
    state: 'up' | 'down' | 'unknown';
    uptime: number;
    samples: number;
    user_samples: number;
    system_samples: number;
    failures_in_a_row: number;
    last_ok_at: number;
    last_error_at: number;
    last_code: string;
    last_message: string;
    errors: Array<{ code: string; message: string; count: number; last_at: number }>;
  };
}

export interface ProbeProgress {
  completed: number;
  total: number;
  succeeded: number;
  failed: number;
  /** Models whose provider is switched off; nothing was sent to them. */
  skipped: number;
}

/** What one account is holding in reset cards. */
export interface CardHolding {
  available: number;
  used: number;
  expired: number;
  total: number;
  /** The unused, unexpired ones, soonest to expire first. */
  cards: Array<{ id: string; name?: string; windows?: string[]; source: string; expires_at: number; created_at: number }>;
}

export type GroupOption = Pick<Group, 'id' | 'name'>;
export type ModelOption = Pick<AdminModel, 'id' | 'display_name' | 'model_id' | 'enabled' | 'provider_name'>;
type ProviderOption = Pick<Provider, 'id' | 'name' | 'kind' | 'enabled'>;
/** An application registered to sign people in with accounts from here. */
export interface SignInApplication {
  id: string;
  client_id: string;
  name: string;
  description: string;
  /** Matched by exact string equality when a code is issued. */
  redirect_uris: string[];
  scopes: string[];
  /** Skips the consent screen. For the operator's own services only. */
  trusted: boolean;
  disabled: boolean;
  /** False for an application with nowhere to keep a secret, which must use PKCE. */
  confidential: boolean;
  created_at: number;
  updated_at: number;
}

interface ApplicationInput {
  name?: string;
  description?: string;
  /** One per line, as the textarea collects them. */
  redirect_uris?: string;
  scopes?: string[];
  trusted?: boolean;
  disabled?: boolean;
  public?: boolean;
}

export interface AdminMailSettings {
  host: string;
  port: number;
  username: string;
  from: string;
  implicit_tls: boolean;
  public_url: string;
  password_set: boolean;
}

interface AdminMailUpdate extends Omit<AdminMailSettings, 'password_set'> {
  password: string;
  clear_password: boolean;
}

export interface AdminUserCheckSettings {
  enabled: boolean;
  exempt_domains: string[];
  failure_mode: 'allow' | 'reject';
  api_key_set: boolean;
}

interface AdminUserCheckUpdate extends Omit<AdminUserCheckSettings, 'api_key_set'> {
  api_key: string;
  clear_api_key: boolean;
}

interface AdminUserCheckTestResult {
  disposable: boolean;
  skipped?: boolean;
}

export type StorageType = 's3' | 'webdav';

/** Instance-wide backup settings and the most recent run. Credential values
 *  are deliberately absent: the API accepts them only on writes. */
export interface AdminBackup {
  type?: StorageType;
  enabled: boolean;
  configured: boolean;
  endpoint: string;
  bucket: string;
  region: string;
  prefix: string;
  webdav_url?: string;
  webdav_username?: string;
  interval_hours: number;
  retention_hours: number;
  retention_days?: number;
  secret_configured: boolean;
  webdav_secret_configured?: boolean;
  running: boolean;
  last_status: '' | 'running' | 'success' | 'error';
  last_started_at: number;
  last_finished_at: number;
  last_success_at: number;
  next_run_at: number;
  last_error: string;
  last_log: string;
}

export interface AdminBackupInput {
  type?: StorageType;
  enabled: boolean;
  endpoint: string;
  bucket: string;
  region: string;
  prefix: string;
  access_key_id: string;
  secret_access_key: string;
  webdav_url?: string;
  webdav_username?: string;
  webdav_password?: string;
  interval_hours: number;
  retention_hours: number;
  retention_days?: number;
}

// What the backoffice sends to make or change a record, named after the field
// the server reads. Typed, so a key spelled wrong is a build failure rather
// than a field the server ignores without a word. A field left out of a PATCH
// keeps what the record holds.

interface AdminReviewTrialInput {
  username: string;
  email: string;
  fields: Record<string, string>;
  from_this_address: number;
  user_agent: string;
}

export interface AdminUserPatch {
  nickname?: string;
  email?: string;
  bio?: string;
  avatar?: string;
  fields?: Record<string, string>;
  role?: Role;
  admin_permissions?: string[];
  group_id?: string;
  group_expires_at?: number;
  api_restricted?: boolean;
  api_restriction_hours?: number;
  api_restriction_reason?: string;
  status?: AccountStatus;
  ban_reason?: string;
}

export interface AdminGroupInput {
  name: string;
  description: string;
  is_default: boolean;
  allow_all_models: boolean;
  api_access: boolean;
  allow_stats: boolean;
  allow_delete_conversations: boolean;
  allow_terminal: boolean;
  show_expiry: boolean;
  billing_mode?: BillingMode;
  billing_multiplier?: number;
  sort_order: number;
  model_ids: string[];
  model_grants: GroupModelGrant[];
}

export interface AdminProviderInput {
  name?: string;
  kind?: ProviderKind;
  base_url?: string;
  allow_insecure?: boolean;
  reasoning_style?: ReasoningStyle;
  timeout_seconds?: number;
  enabled?: boolean;
  sort_order?: number;
  anthropic_version?: string;
  key_rotation?: KeyRotation;
  /** Keys typed in this save, appended after the kept ones. */
  api_keys?: string[];
  /** Which stored keys stay, by position at `key_revision`. */
  keep_keys?: number[];
  key_revision?: number;
  headers?: Record<string, string>;
  /** A duplicate names the provider whose keys it takes, which this page never holds. */
  copy_key_from?: string;
}

export interface AdminModelInput {
  provider_id?: string;
  model_id?: string;
  api_name?: string;
  display_name?: string;
  description?: string;
  avatar?: string;
  system_prompt?: string;
  route_to_id?: string;
  reasoning_style?: ReasoningStyle | '';
  reasoning_tiers?: ReasoningTier[];
  request_override?: string;
  enabled?: boolean;
  hidden?: boolean;
  sort_order?: number;
  supports_reasoning?: boolean;
  supports_images?: boolean;
  supports_vision?: boolean;
  supports_streaming?: boolean;
  supports_system_prompt?: boolean;
  supports_tools?: boolean;
  supports_image_gen?: boolean;
  supports_chat_image_gen?: boolean;
  supports_tts?: boolean;
  supports_asr?: boolean;
  emulate_tools?: boolean;
  context_window?: number;
  max_output_tokens?: number;
  request_weight?: number;
  input_token_weight?: number;
  output_token_weight?: number;
  reasoning_token_weight?: number;
  pricing_mode?: PricingMode;
  input_price_per_m?: number;
  output_price_per_m?: number;
  thinking_price_per_m?: number;
  cache_read_price_per_m?: number;
  cache_write_price_per_m?: number;
  cache_write_1h_price_per_m?: number;
  request_price?: number;
  price_multiplier?: number;
  pricing_tier_mode?: TierMode;
  pricing_tiers?: PricingTier[];
  enable_prompt_cache?: boolean;
  group_grants?: ModelGroupGrant[];
}

export interface AdminBonusPoolInput {
  reset_period: BonusPool['reset_period'];
  reset_amount: number;
  per_user_daily: number;
  /** The starting balance, sent only when the pool is made. */
  amount?: number;
}

interface AdminBonusBarInput {
  name: string;
  description: string;
  kind: BonusBarRow['kind'];
  toggle_mode: BonusBarRow['toggle_mode'];
  default_on: boolean;
  show_total: boolean;
  model_ids: string[];
  default_expires_at: number;
  active: boolean;
  pool?: AdminBonusPoolInput | undefined;
}

interface AdminCodeInput {
  code: string;
  name: string;
  windows: string[];
  count: number;
  cards: number;
  card_days: number;
  expires_at: number;
}

interface AdminInviteInput {
  count: number;
  code: string;
  max_uses: number;
  expires_at: number;
  group_id: string;
  group_days: number;
  group_days_max: number;
  note: string;
  kind?: InviteKind;
  name?: string;
  allow_existing?: boolean;
}

interface AdminPolicyInput {
  scope: QuotaPolicy['scope'];
  scope_id: string;
  rpm: number | null;
  tpm: number | null;
  windows: Partial<Record<QuotaWindowKind, QuotaLimits>>;
}

interface AdminAnnouncementInput {
  title: string;
  body: string;
  display_mode: DisplayMode;
  dismiss_after_seconds: number;
  published: boolean;
  pinned: boolean;
}

/**
 * A list read's filters, as an object or as the URLSearchParams a page built
 * them in. The method adds the `?`, and nothing when there is nothing to send:
 * some of these used to want it from the caller and others added their own,
 * so every call site had to know which one it was talking to.
 */
export type AdminQuery = URLSearchParams | Record<string, string | number | boolean | undefined>;

/** A query as the parameters it sends, for a caller (or a test) that reads one back. */
export function adminQueryParams(query?: AdminQuery): URLSearchParams {
  if (query instanceof URLSearchParams) return query;
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query ?? {})) {
    if (value !== undefined) params.set(key, String(value));
  }
  return params;
}

function withQuery(path: string, query?: AdminQuery): string {
  const text = adminQueryParams(query).toString();
  return text ? `${path}?${text}` : path;
}

/** Where a plugin stands on this instance. Only a compiled-in one is ever `available`. */
type PluginState = 'available' | 'enabled' | 'disabled';

export interface PluginText {
  en: string;
  zh: string;
}

/** One plugin as the plugins screen lists it; see plugin.Info on the server. */
export interface AdminPlugin {
  name: string;
  state: PluginState;
  missing?: boolean;
  manifest: {
    version: string;
    title: PluginText;
    description: PluginText;
    author?: string;
    homepage?: string;
    license?: string;
  };
  installed: { version?: string; at?: number; by?: string; updated_at?: number; updated_by?: string };
  /** "builtin" is compiled into the binary; "package" was installed from an archive. */
  kind: 'builtin' | 'package';
  /** What a package asked for, and was granted. */
  permissions: string[];
  sha256?: string;
  size?: number;
  /** "upload" for what an operator installed, "bundled" for what the deployment shipped. */
  source?: 'upload' | 'bundled';
  has_ui?: boolean;
  /** Why an installed package is not running, when it is not. */
  fault?: string;
  contributions: {
    settings: Array<{ key: string; default: string; secret?: boolean }>;
    fields: string[];
    guards: string[];
    captcha_modes: string[];
    admin_routes: Array<{ pattern: string; permission: string }>;
    public_routes: string[];
    commands: string[];
    migrations: string[];
    purges: boolean;
  };
  /** The setting keys this administrator may read and write, each by its own grant. */
  writable_settings: string[];
}

export interface PluginChange {
  /** Null when the change removed a package: there is nothing left to describe. */
  plugin: AdminPlugin | null;
  plugins: AdminPlugin[];
  two_factor_required?: boolean;
}

/** One setting of a package, as its manifest describes it for the install dialog. */
export interface PackageSetting {
  key: string;
  default?: string;
  secret?: boolean;
  enum?: string[];
  pattern?: string;
  initial?: boolean;
  label?: Partial<PluginText>;
  hint?: Partial<PluginText>;
}

/** What the server read out of an uploaded package: everything it asks for and says. */
export interface PluginPreview {
  /** Confirms it; the archive is held on the server for a while under this. */
  token: string;
  manifest: {
    name: string;
    version: string;
    title: Partial<PluginText>;
    description: Partial<PluginText>;
    author?: string;
    homepage?: string;
    license?: string;
    permissions?: string[];
    settings?: PackageSetting[];
    ui?: { module: string };
    backend?: string;
  };
  sha256: string;
  size: number;
  action: 'install' | 'update' | 'unchanged';
  existing?: { version: string; state: PluginState; source: string; sha256: string };
  /** Things to know that are not reasons to refuse: "ui", "downgrade". */
  warnings: string[];
}

// The three selectors below all read one document, which carries every list at
// once. A page that asks for two of them in the same moment (the model editor
// loads providers and groups together) sends one request between them. Only a
// call still in flight shares the answer: a call made after a save must read
// again, because the document may have changed since.
let referencesInFlight: Promise<unknown> | null = null;
function references<T>(): Promise<T> {
  if (!referencesInFlight) {
    referencesInFlight = api.get<unknown>('/api/admin/references').finally(() => { referencesInFlight = null; });
  }
  return referencesInFlight as Promise<T>;
}

export const adminApi = {
  plugins: () => api.get<{ plugins: AdminPlugin[]; two_factor_required?: boolean }>('/api/admin/plugins'),
  installPlugin: (name: string, enable: boolean, settings: Record<string, string>, code?: string) => {
    const body: { enable: boolean; settings: Record<string, string>; two_factor_code?: string } = { enable, settings };
    if (code) body.two_factor_code = code;
    return api.post<PluginChange>(`/api/admin/plugins/${encodeURIComponent(name)}/install`, body);
  },
  previewPlugin: (file: File) => {
    const form = new FormData();
    form.append('file', file);
    return api.upload<{ preview: PluginPreview }>('/api/admin/plugins/preview', form);
  },
  installPluginPackage: (token: string, enable: boolean, settings: Record<string, string>, code?: string) => {
    const body: { token: string; enable: boolean; settings: Record<string, string>; two_factor_code?: string } = { token, enable, settings };
    if (code) body.two_factor_code = code;
    return api.post<PluginChange & { did: 'install' | 'update' | 'adopt' }>('/api/admin/plugins/install-package', body);
  },
  enablePlugin: (name: string, code?: string) =>
    api.post<PluginChange>(`/api/admin/plugins/${encodeURIComponent(name)}/enable`, code ? { two_factor_code: code } : {}),
  disablePlugin: (name: string, code: string) =>
    api.post<PluginChange>(`/api/admin/plugins/${encodeURIComponent(name)}/disable`, { two_factor_code: code }),
  uninstallPlugin: (name: string, purge: boolean, code: string) =>
    api.post<PluginChange>(`/api/admin/plugins/${encodeURIComponent(name)}/uninstall`, { purge, two_factor_code: code }),
  mail: () => api.get<AdminMailSettings>('/api/admin/mail'),
  saveMail: (body: AdminMailUpdate) => api.put<AdminMailSettings>('/api/admin/mail', body),
  testMail: (to: string) => api.post<void>('/api/admin/mail/test', { to }),
  userCheck: () => api.get<AdminUserCheckSettings>('/api/admin/usercheck'),
  saveUserCheck: (body: AdminUserCheckUpdate) => api.put<AdminUserCheckSettings>('/api/admin/usercheck', body),
  testUserCheck: (email: string) => api.post<AdminUserCheckTestResult>('/api/admin/usercheck/test', { email }),
  groupOptions: () => references<{ groups: GroupOption[] }>(),
  modelOptions: () => references<{ models: ModelOption[] }>(),
  providerOptions: () => references<{ providers: ProviderOption[] }>(),
  memberOptions: (query: AdminQuery) => api.get<{ users: Account[]; total: number }>(withQuery('/api/admin/member-options', query)),
  dashboard: (metric: UsageMetric = 'credits') =>
    api.get<Dashboard>(`/api/admin/dashboard?metric=${metric}&${zoneQuery()}`),
  meta: () => api.get<Meta>('/api/admin/meta'),
  // Super administrators only: the server answers 403 to everyone else, so the
  // caller checks the role first rather than relying on that refusal.
  update: () => api.get<UpdateStatus>('/api/admin/update'),
  tryReview: (body: AdminReviewTrialInput) =>
    api.post<{ ran: boolean; decision: 'allow' | 'restrict' | 'refuse'; reason: string }>(
      '/api/admin/security/review', body),
  // The applications allowed to use this instance as a sign-in. Registering
  // one answers with its client secret, once; nothing can show it again.
  applications: () =>
    api.get<{ applications: SignInApplication[]; issuer: string; scopes: string[] }>(
      '/api/admin/applications',
    ),
  createApplication: (input: ApplicationInput) =>
    api.post<{ application: SignInApplication; client_secret: string }>(
      '/api/admin/applications', input,
    ),
  updateApplication: (id: string, input: ApplicationInput) =>
    api.patch<{ application: SignInApplication }>(`/api/admin/applications/${encodeURIComponent(id)}`, input),
  rotateApplicationSecret: (id: string) =>
    api.post<{ client_secret: string }>(`/api/admin/applications/${encodeURIComponent(id)}/secret`, {}),
  deleteApplication: (id: string) =>
    api.delete<void>(`/api/admin/applications/${encodeURIComponent(id)}`),
  twoFactorAdoption: () => api.get<TwoFactorAdoption>('/api/admin/security/two-factor'),
  securityEvents: (query?: AdminQuery) =>
    api.get<{ events: SecurityEvent[]; total: number; limit: number; offset: number }>(
      withQuery('/api/admin/security/events', query),
    ),
  health: (hours = 24) =>
    api.get<{
      hours: number;
      models: ModelHealth[];
      policy: {
        probe: boolean;
        window_mins: number;
        disable_after: number;
        disable_below?: number;
        warn_below?: number;
        show_users?: boolean;
        retain_days?: number;
        reset_at?: number;
      };
    }>(`/api/admin/health?hours=${hours}`),
  probeAllModels: (onProgress: (progress: ProbeProgress) => void, options?: { signal?: AbortSignal }) =>
    streamProbeAllModels(onProgress, options?.signal),
  resetHealth: () =>
    api.post<{ reset_at: number; probes_cleared: number; models_reenabled: number }>(
      '/api/admin/health/reset',
    ),
  resources: () => api.get<Resources>('/api/admin/resources'),

  users: (query?: AdminQuery) => api.get<{ users: Account[]; total: number }>(withQuery('/api/admin/users', query)),
  user: (id: string) =>
    api.get<{
      user: Account;
      usage: UsageSummary;
      lifetime: UsageTotals;
      /** Every model this account has used, by tokens: what it spends on. */
      models?: UsageBreakdown[];
      policy: QuotaPolicy;
      cards: CardHolding;
    }>(`/api/admin/users/${encodeURIComponent(id)}`),
  updateUser: (id: string, patch: AdminUserPatch) =>
    api.patch<{ user: Account }>(`/api/admin/users/${encodeURIComponent(id)}`, patch),
  deleteUser: (id: string) => api.delete<void>(`/api/admin/users/${encodeURIComponent(id)}`),
  resetPassword: (id: string, newPassword: string) =>
    api.post<void>(`/api/admin/users/${encodeURIComponent(id)}/password`, { new_password: newPassword }),
  resetTwoFactor: (id: string) =>
    api.delete<{ user: Account }>(`/api/admin/users/${encodeURIComponent(id)}/two-factor`),
  // Only ever the record, never the token: the server keeps a digest, so
  // there is nothing an administrator could be shown even in principle.
  userKeys: (id: string) => api.get<{ keys: ApiKey[] }>(`/api/admin/users/${encodeURIComponent(id)}/keys`),
  revokeUserKey: (id: string, keyID: string) =>
    api.delete<void>(`/api/admin/users/${encodeURIComponent(id)}/keys/${encodeURIComponent(keyID)}`),

  // The cards alone, for the panel to re-read after a card changes: the
  // account detail would read usage and limits that change never touched.
  userCards: (id: string) => api.get<{ cards: CardHolding }>(`/api/admin/users/${encodeURIComponent(id)}/cards`),
  userWallet: (id: string, limit = 20) =>
    api.get<{ wallet: WalletSnapshot; entries: WalletLedgerEntry[]; total: number }>(`/api/admin/users/${encodeURIComponent(id)}/wallet?limit=${limit}`),
  adjustUserWallet: (id: string, body: { delta: number; note?: string; allow_negative?: boolean }) =>
    api.post<{ wallet: WalletSnapshot }>(`/api/admin/users/${encodeURIComponent(id)}/wallet/adjust`, body),

  userSessions: (id: string) => api.get<{ sessions: AdminSession[] }>(`/api/admin/users/${encodeURIComponent(id)}/sessions`),
  revokeUserSession: (id: string, sessionID: string) =>
    api.delete<void>(`/api/admin/users/${encodeURIComponent(id)}/sessions/${encodeURIComponent(sessionID)}`),
  revokeAllUserSessions: (id: string) => api.delete<void>(`/api/admin/users/${encodeURIComponent(id)}/sessions`),

  userConversations: (id: string, query?: AdminQuery) =>
    api.get<{ conversations: Conversation[]; total: number }>(withQuery(`/api/admin/users/${encodeURIComponent(id)}/conversations`, query)),
  userTranscript: (id: string, conversationID: string) =>
    api.get<{ conversation: Conversation; messages: Message[] }>(
      `/api/admin/users/${encodeURIComponent(id)}/conversations/${encodeURIComponent(conversationID)}`,
    ),

  groups: () => api.get<{ groups: Group[]; policies: QuotaPolicy[] }>('/api/admin/groups'),
  assignGroupMembers: (id: string, user_ids: string[], expires_at: number) =>
    api.post<{ updated: number }>(`/api/admin/groups/${encodeURIComponent(id)}/members`, { user_ids, expires_at }),
  createGroup: (body: AdminGroupInput) => api.post<{ group: Group }>('/api/admin/groups', body),
  updateGroup: (id: string, body: Partial<AdminGroupInput>) =>
    api.patch<{ group: Group }>(`/api/admin/groups/${encodeURIComponent(id)}`, body),
  deleteGroup: (id: string) => api.delete<{ moved_to: string }>(`/api/admin/groups/${encodeURIComponent(id)}`),

  providers: () => api.get<{ providers: Provider[] }>('/api/admin/providers'),
  createProvider: (body: AdminProviderInput) =>
    api.post<{ provider: Provider }>('/api/admin/providers', body),
  updateProvider: (id: string, body: AdminProviderInput) =>
    api.patch<{ provider: Provider }>(`/api/admin/providers/${encodeURIComponent(id)}`, body),
  deleteProvider: (id: string) => api.delete<void>(`/api/admin/providers/${encodeURIComponent(id)}`),
  detect: (id: string) =>
    api.post<{ models: Array<{ model_id: string; display_name: string; configured: boolean }> }>(
      `/api/admin/providers/${encodeURIComponent(id)}/detect`,
    ),

  models: (providerID?: string) =>
    api.get<{ models: AdminModel[] }>(
      `/api/admin/models${providerID ? `?provider_id=${encodeURIComponent(providerID)}` : ''}`,
    ),
  createModel: (body: AdminModelInput) => api.post<{ model: AdminModel }>('/api/admin/models', body),
  importModels: (models: unknown[]) =>
    api.post<{ created: number; updated: number; skipped: string[] }>(
      '/api/admin/models/import', { models }),
  updateModel: (id: string, body: AdminModelInput) =>
    api.patch<{ model: AdminModel }>(`/api/admin/models/${encodeURIComponent(id)}`, body),
  bonusBars: () => api.get<{ bars: BonusBarRow[] }>('/api/admin/bonus/bars'),
  saveBonusBar: (id: string | null, body: AdminBonusBarInput) =>
    id
      ? api.put<{ bar: BonusBarRow }>(`/api/admin/bonus/bars/${encodeURIComponent(id)}`, body)
      : api.post<{ bar: BonusBarRow }>('/api/admin/bonus/bars', body),
  deleteBonusBar: (id: string) => api.delete<void>(`/api/admin/bonus/bars/${encodeURIComponent(id)}`),
  grantBonus: (id: string, body: BonusGrantBody) =>
    api.post<{ granted: number; amount: number; expires_at: number }>(
      `/api/admin/bonus/bars/${encodeURIComponent(id)}/grants`, body),
  bonusGrants: (id: string, offset = 0) =>
    api.get<{ grants: BonusGrantRow[]; total: number }>(
      `/api/admin/bonus/bars/${encodeURIComponent(id)}/grants?limit=20&offset=${offset}`),
  adjustBonusPool: (id: string, op: 'add' | 'set', amount: number) =>
    api.post<{ pool: BonusPool }>(`/api/admin/bonus/bars/${encodeURIComponent(id)}/pool`, { op, amount }),
  revokeBonusGrant: (id: string) =>
    api.delete<{ revoked: number }>(`/api/admin/bonus/grants/${encodeURIComponent(id)}`),
  checkinSettings: () => api.get<CheckinSettings>('/api/admin/checkin'),
  saveCheckinSettings: (body: CheckinSettings) => api.put<CheckinSettings>('/api/admin/checkin', body),
  codes: () => api.get<{ codes: RedemptionCode[] }>('/api/admin/codes'),
  createCode: (body: AdminCodeInput) =>
    api.post<{ codes: RedemptionCode[] }>('/api/admin/codes', body),
  codeRedemptions: (id: string) =>
    api.get<{ redemptions: CodeRedemption[] }>(`/api/admin/codes/${encodeURIComponent(id)}/redemptions`),
  deleteCode: (id: string) => api.delete<void>(`/api/admin/codes/${encodeURIComponent(id)}`),
  invites: (query?: AdminQuery) =>
    api.get<{ codes: InviteCode[]; total: number }>(withQuery('/api/admin/invites', query)),
  createInvites: (body: AdminInviteInput) =>
    api.post<{ codes: InviteCode[] }>('/api/admin/invites', body),
  revokeInvite: (id: string) =>
    api.delete<{ code: InviteCode }>(`/api/admin/invites/${encodeURIComponent(id)}`),
  // `total` counts every use, while `uses` is only the newest page of them.
  inviteUses: (id: string) =>
    api.get<{ uses: InviteUse[]; total: number }>(`/api/admin/invites/${encodeURIComponent(id)}/uses`),
  inviteStats: () => api.get<InviteStats>('/api/admin/invites/stats'),
  grantCards: (userID: string, body: { name?: string; windows?: string[]; cards: number; expires_at: number }) =>
    api.post<void>(`/api/admin/users/${encodeURIComponent(userID)}/cards`, body),
  // Moves cards the account already holds. Omitting card_ids means every
  // unused one, expired included — which is what "their card ran out" asks
  // for and what granting another one would get wrong.
  rescheduleCards: (userID: string, body: { expires_at: number; card_ids?: string[] }) =>
    api.patch<{ moved: number }>(`/api/admin/users/${encodeURIComponent(userID)}/cards`, body),
  // Takes one unused card back. Nothing is sent to the account: cards arrive
  // without a message and they leave the same way.
  revokeCard: (userID: string, cardID: string) =>
    api.delete<void>(`/api/admin/users/${encodeURIComponent(userID)}/cards/${encodeURIComponent(cardID)}`),
  reorderModels: (ids: string[]) =>
    api.put<void>('/api/admin/models/order', { ids }),
  resetQuota: (body: { scope: 'all' | 'group' | 'user'; id?: string }) =>
    api.post<{ accounts: number }>('/api/admin/usage/reset', body),
  deleteModel: (id: string) => api.delete<void>(`/api/admin/models/${encodeURIComponent(id)}`),

  logs: (query?: AdminQuery) =>
    api.get<{ entries: LogEntry[]; total: number; limit: number; offset: number }>(
      withQuery('/api/admin/logs', query),
    ),
  logContentSettings: () => api.get<{ enabled: boolean }>('/api/admin/logs/content-settings'),
  setLogContentSettings: (enabled: boolean) => api.put<{ enabled: boolean }>('/api/admin/logs/content-settings', { enabled }),
  logContent: (id: string) => api.get<{ body: string; truncated: boolean }>(`/api/admin/logs/${encodeURIComponent(id)}/content`),
  pruneLogContents: (days: number) => api.post<{ removed: number }>('/api/admin/logs/content/prune', { days }),
  logFacets: (query?: AdminQuery) => api.get<LogFacets>(withQuery('/api/admin/logs/facets', query)),

  audit: (query?: AdminQuery) =>
    api.get<{ entries: AuditEntry[]; total: number; limit: number; offset: number }>(
      withQuery('/api/admin/audit', query),
    ),
  auditFacets: (query?: AdminQuery) => api.get<AuditFacets>(withQuery('/api/admin/audit/facets', query)),
  auditEntry: (id: string) =>
    api.get<{ entry: AuditEntry }>(`/api/admin/audit/${encodeURIComponent(id)}`),

  usage: (query?: AdminQuery, options?: RequestOptions) =>
    api.get<UsageReport>(withQuery('/api/admin/usage', query), options),
  // One dimension alone — who used a model, what an account used — for a panel
  // that should not pay for the whole report.
  usageBreakdown: (dimension: UsageDimension, query?: AdminQuery, options?: RequestOptions) => {
    const params = new URLSearchParams({ dimension });
    adminQueryParams(query).forEach((value, key) => params.append(key, value));
    return api.get<{ rows: UsageBreakdown[] }>(withQuery('/api/admin/usage/breakdown', params), options);
  },
  usageRecords: (query?: AdminQuery, options?: RequestOptions) =>
    api.get<{ records: UsageRecord[]; total: number }>(withQuery('/api/admin/usage/records', query), options),
  usageAllowances: (query?: AdminQuery, options?: RequestOptions) =>
    api.get<AllowanceList>(withQuery('/api/admin/usage/allowances', query), options),
  rpm: (query?: AdminQuery) =>
    api.get<{ rpm: number }>(withQuery('/api/admin/usage/rpm', query)),

  policies: () => api.get<{ policies: QuotaPolicy[] }>('/api/admin/quota/policies'),
  savePolicy: (policy: AdminPolicyInput) =>
    api.put<{ policy: QuotaPolicy }>('/api/admin/quota/policies', policy),

  settings: () =>
    api.get<{
      settings: Record<string, string>;
      groups?: GroupOption[];
      mail_configured?: boolean;
      attachments?: HeldAttachments;
      backgrounds?: Record<string, SiteBackground>;
      logo_url?: string;
      signup_review_prompt_default?: string;
    }>(
      '/api/admin/settings',
    ),
  saveSettings: (values: Record<string, string>) =>
    api.put<{ settings: Record<string, string> }>('/api/admin/settings', values),
  backup: () => api.get<AdminBackup>('/api/admin/backup'),
  saveBackup: (input: AdminBackupInput) => api.put<void>('/api/admin/backup', input),
  testBackup: () => api.post<{ ok: true }>('/api/admin/backup/test', {}),
  runBackup: () => api.post<{ ok: true; running: true }>('/api/admin/backup/run', {}),
  uploadLoginBackground: (variant: string, mime: string, data: string) =>
    api.put<{ url: string; updated_at: number }>(`/api/admin/login-background/${encodeURIComponent(variant)}`, { mime, data }),
  uploadBackgroundHTML: (variant: string, html: string) =>
    api.put<{ url: string; html: true; updated_at: number }>(`/api/admin/login-background/${encodeURIComponent(variant)}`, { html }),
  deleteLoginBackground: (variant: string) =>
    api.delete<void>(`/api/admin/login-background/${encodeURIComponent(variant)}`),
  uploadSiteLogo: (mime: string, data: string) =>
    api.put<{ url: string; updated_at: number }>('/api/admin/logo', { mime, data }),
  deleteSiteLogo: () =>
    api.delete<void>('/api/admin/logo'),
  // The daily purge, on demand. Same operation, without waiting for 03:00.
  purgeAttachments: () =>
    api.post<{ purged: number; attachments: HeldAttachments }>('/api/admin/attachments/purge'),
  // More forgiving than saveSettings: identifiers that mean nothing on this
  // instance are cleared and named back rather than failing the whole file.
  importSettings: (values: Record<string, string>) =>
    api.post<{ settings: Record<string, string>; applied: number; skipped: string[] }>(
      '/api/admin/settings/import',
      values,
    ),

  announcements: () => api.get<{ announcements: Announcement[] }>('/api/admin/announcements'),
  createAnnouncement: (body: AdminAnnouncementInput) =>
    api.post<{ announcement: Announcement }>('/api/admin/announcements', body),
  updateAnnouncement: (id: string, body: AdminAnnouncementInput) =>
    api.patch<{ announcement: Announcement }>(`/api/admin/announcements/${encodeURIComponent(id)}`, body),
  deleteAnnouncement: (id: string) => api.delete<void>(`/api/admin/announcements/${encodeURIComponent(id)}`),

  feedback: (query?: AdminQuery) =>
    api.get<{
      feedback: Feedback[];
      total: number;
      offset: number;
      summary: FeedbackSummary;
    }>(withQuery('/api/admin/feedback', query)),
  // Fetching a thread is also what marks it read on the operator's side:
  // there is no other reason to open one.
  feedbackThread: (id: string) => api.get<FeedbackThread>(`/api/admin/feedback/${encodeURIComponent(id)}`),
  replyToFeedback: (id: string, body: string) =>
    api.post<FeedbackReply>(`/api/admin/feedback/${encodeURIComponent(id)}/replies`, { body }),
  deleteFeedbackReply: (id: string, replyID: string) =>
    api.delete<void>(`/api/admin/feedback/${encodeURIComponent(id)}/replies/${encodeURIComponent(replyID)}`),
  // Status is the only thing about the report itself an operator may change:
  // the words are what somebody wrote.
  setFeedbackStatus: (id: string, status: FeedbackStatus) =>
    api.patch<Feedback>(`/api/admin/feedback/${encodeURIComponent(id)}`, { status }),
  deleteFeedback: (id: string) => api.delete<void>(`/api/admin/feedback/${encodeURIComponent(id)}`),
};

async function streamProbeAllModels(
  onProgress: (progress: ProbeProgress) => void,
  signal?: AbortSignal,
): Promise<ProbeProgress> {
  // Aborting the request closes the connection, and the server stops probing
  // the models it has not reached yet: the browser's disconnect is its cancel.
  const response = await fetchApi('/api/admin/health/probe', {
    method: 'POST',
    credentials: 'same-origin',
    headers: { Accept: 'text/event-stream' },
    ...(signal ? { signal } : {}),
  });
  if (!response.ok) {
    const body = (await response.json().catch(() => null)) as
      | { error?: { code?: string; message?: string } }
      | null;
    noteBackofficeRefusal(body?.error?.code);
    noteSessionEnded(body?.error?.code, response);
    throw new ApiError(
      response.status,
      body?.error?.code ?? 'probe',
      body?.error?.message ?? t('probeAllModelsFailed'),
    );
  }
  if (!response.body) throw new ApiError(0, 'stream', t('probeAllModelsFailed'));

  // Widened by hand: the callback assigns it, and TypeScript does not see
  // assignments made inside a callback, so it would narrow this to null.
  let finished = null as ProbeProgress | null;
  // A frame that is not JSON is dropped rather than failing the whole probe,
  // but counted, so a run that lost frames says so instead of looking clean.
  let unreadable = 0;
  // readSSE cancels the body before it rethrows, so an error frame or an
  // abort closes the connection now rather than when the collector gets to it.
  await readSSE(response.body, ({ event, data }) => {
    let payload: ProbeProgress;
    try {
      payload = JSON.parse(data) as ProbeProgress;
    } catch {
      unreadable += 1;
      return;
    }
    if (event === 'error') throw new ApiError(500, 'probe', t('probeAllModelsFailed'));
    if (event === 'progress') onProgress(payload);
    else if (event === 'done') finished = payload;
  });
  if (unreadable) console.warn(`model probe: ${unreadable} unreadable frame(s) dropped`);
  if (!finished) throw new ApiError(0, 'stream', t('probeAllModelsFailed'));
  return finished;
}

export type { Account, Role, AccountStatus, Conversation, Message };

/** The empty policy an editor starts from when a scope has no row yet. */
export function emptyPolicy(scope: QuotaPolicy['scope'], scopeID: string): QuotaPolicy {
  const blank: QuotaLimits = { enabled: null, requests: null, tokens: null, credits: null };
  return {
    id: '',
    scope,
    scope_id: scopeID,
    rpm: null,
    tpm: null,
    windows: { '5h': { ...blank }, '1w': { ...blank }, '1m': { ...blank } },
    updated_at: 0,
  };
}
