// The chat surface's state: conversations, the open transcript, the turn
// being streamed, and what is attached to the next message.
//
// Ported from the standalone build with its behaviour intact — the same
// optimistic rewind before a turn, the same authoritative reload after one,
// the same "abort the fetch is the stop button" cancellation.
//
// What changed is that the render is no longer part of it. The hand-written
// version rebuilt the whole transcript on every change with a hand-rolled
// fast path for the streaming message; here the state is refs and Vue only
// touches the message that moved. The fast path was the thing most likely to
// go subtly wrong, and it is gone rather than reimplemented.

import { computed, ref, shallowRef } from 'vue';
import {
  archiveConversation as archiveConversationApi,
  deleteAllConversations,
  deleteConversation,
  getConversation,
  listConversations,
  moveConversation as moveConversationApi,
  pinConversation,
  renameConversation,
  sendTurn,
  uploadAttachment,
  type AttachmentRef,
  type Conversation,
  type Message,
} from '@/api/chat';
import { ApiError } from '@/api/client';
import { t, type StringKey } from '@/composables/useI18n';
import { apiErrorText, storedErrorText } from '@/lib/api-error';
import { refreshProjects } from '@/stores/projects';
import { pendingProjectID } from '@/stores/workspace';
import { currentPreferences, currentUser, onSignOut, siteInfo } from '@/stores/session';
import { ImageError, prepareImage, type PreparedImage } from './image';
import { currentModel, reasoning, restorePreferences } from './useModels';
import { markFlying, resetFlightState } from './useSendAnimation';

export const MAX_MESSAGE_CHARS = 32000;
const MAX_IMAGES = 6;
/**
 * How many conversations each of the rail's two reads asks for — the server's
 * own default, asked for by name so the rail can tell when a read came back
 * full and its search, which only filters what is held, may be missing older
 * ones.
 */
export const RAIL_LIMIT = 60;
const SUGGESTIONS_SHOWN = 3;

// A text file becomes part of the message rather than an attachment: both
// provider protocols take images and text, and nothing else, so a document
// that a model can read as characters belongs in the prompt. Anything else —
// a PDF, a spreadsheet — would have to be converted server-side, which is a
// feature and not a file picker.
const MAX_FILE_BYTES = 256 * 1024;
const MAX_FILE_CHARS = 24000;
const TRUNCATION_MARK = '\n… (truncated)';

export const TEXT_FILE_ACCEPT = [
  '.txt', '.md', '.markdown', '.csv', '.tsv', '.json', '.jsonl', '.yaml', '.yml',
  '.toml', '.ini', '.cfg', '.conf', '.env', '.log', '.xml', '.html', '.css',
  '.js', '.jsx', '.ts', '.tsx', '.go', '.rs', '.py', '.rb', '.java', '.kt',
  '.c', '.h', '.cc', '.cpp', '.hpp', '.cs', '.php', '.swift', '.sh', '.bash',
  '.zsh', '.ps1', '.sql', '.graphql', '.proto', '.dockerfile', '.gitignore',
  'text/*',
].join(',');

// Far more suggestions than fit on screen, so each visit offers a different
// three. A fixed trio is read once and then becomes furniture; a rotating one
// keeps suggesting things the user did not know to ask for.
const SUGGESTION_KEYS = [
  'suggestionExplain', 'suggestionBrainstorm', 'suggestionWrite', 'suggestionSummarize',
  'suggestionDebug', 'suggestionPlan', 'suggestionCompare', 'suggestionRewrite',
  'suggestionLearn', 'suggestionDecide', 'suggestionDraft', 'suggestionCritique',
] as const;

/** A message being streamed, before it becomes a row. */
/**
 * What the server last said about this turn's search. Kept on the pending
 * block rather than as a flash because it describes the wait the reader is
 * in, and it goes away with the block when the first token arrives.
 */
export interface SearchState {
  state: 'searching' | 'found' | 'empty' | 'failed';
  count: number;
}

export interface Pending {
  answer: string;
  reasoning: string;
  /** When the turn was sent, so the timer under it counts from the send. */
  startedAt: number;
  /** Null when this turn did not search. */
  search: SearchState | null;
}

interface ComposerAttachment {
  ref: AttachmentRef;
  preview: string;
}

// --- state ---------------------------------------------------------------------

export const conversations = ref<Conversation[]>([]);
export const activeID = ref('');
/**
 * The conversation being read while the previous one's rows are still on
 * screen. Nothing may be sent or saved against those rows meanwhile: they
 * belong to the conversation the reader just left, not to `activeID`.
 */
export const openingID = ref('');
/**
 * Which open is the newest. A reader can leave a conversation and come back
 * while the first read is still out; both reads then finish with the same
 * `activeID`, so the id alone cannot tell the older one it has been replaced.
 */
let openRead = 0;
/**
 * Read against the open conversation, so a new chat started while an earlier
 * read is still out is not held by it.
 */
export const opening = computed(() => openingID.value !== '' && openingID.value === activeID.value);
/**
 * How long a switch's rise stays on, for the transcript and the rail's row.
 * A little over the 0.34s the rise animations in _chat.scss run, so their last
 * frame is not cut off by the class going.
 */
export const RISE_MS = 400;
export const messages = ref<Message[]>([]);
export const busy = ref(false);
export const editingID = ref('');
export const justSentID = ref('');
export const recentReasoningID = ref('');
export const historyOpen = ref(false);
export const flash = ref('');
export const pending = ref<Pending | null>(null);
/**
 * The conversation the streaming turn belongs to, so the rail can mark the
 * row that is still writing while the reader is somewhere else.
 */
export const pendingID = ref('');
export const attachments = ref<ComposerAttachment[]>([]);
export const draft = ref('');
/** True while files are being dragged over the transcript. */
export const dragging = ref(false);
export const suggestions = ref<Array<(typeof SUGGESTION_KEYS)[number]>>(pickSuggestions(SUGGESTIONS_SHOWN));

// A ref, not a plain variable: stoppable is computed from it, and a plain
// variable would leave that computed stale when a turn hands over to its
// post-turn reload.
const controller = shallowRef<AbortController | null>(null);
// Bumped by resetChat. Whatever an await brings back after a sign-out was
// asked for by the account that signed out, so it is dropped rather than
// written into the next account's composer or rail.
let generation = 0;

/**
 * Deltas arrive faster than the screen redraws, so they are applied per frame.
 *
 * A model streams tokens tens of times a second, and every one of them used to
 * replace the pending message outright — which re-parses the whole answer into
 * DOM (chat/markdown.ts rebuilds the subtree rather than patching it) and reads
 * the scroll geometry back. That is work proportional to the answer so far,
 * done once per token, so a long answer grew slower the longer it got.
 * Buffering into one animation frame bounds it at the refresh rate, which is
 * all a reader can see in any case.
 */
let frame = 0;
let bufferedAnswer = '';
let bufferedReasoning = '';

/** Exported so a test can prove the per-frame bound rather than assume it. */
export function flushDeltas() {
  frame = 0;
  const answer = bufferedAnswer;
  const reasoning = bufferedReasoning;
  bufferedAnswer = '';
  bufferedReasoning = '';
  if (!answer && !reasoning) return;
  if (pending.value) {
    pending.value = {
      ...pending.value,
      answer: pending.value.answer + answer,
      reasoning: pending.value.reasoning + reasoning,
    };
  }
  scrollToEnd();
}

/** Buffers one delta. Exported alongside flushDeltas, and for the same reason. */
export function bufferDelta(answer: string, reasoning = '') {
  bufferedAnswer += answer;
  bufferedReasoning += reasoning;
  if (!frame) frame = requestAnimationFrame(flushDeltas);
}

/**
 * Applies whatever is still buffered and stops the pending frame.
 *
 * Called when a turn ends, so the next one cannot inherit the tail of this
 * one — and because a background tab never runs an animation frame, which
 * would otherwise leave the buffer holding a whole answer.
 *
 * Exported alongside the other two so the cross-turn drain is covered.
 */
export function settleDeltas() {
  if (frame) cancelAnimationFrame(frame);
  flushDeltas();
}

/**
 * Where the transcript should scroll to, and whether it may.
 *
 * Set by the store, read by the surface: yanking the view back while somebody
 * is reading an earlier part of an answer is worse than letting it run off
 * screen, so the component decides whether it was at the end and the store
 * only says that something arrived.
 */
export const scrollTick = ref(0);
export const switchTick = ref(0);

/**
 * Which view the streamed block belongs to.
 *
 * Switching conversations does not wait for a turn any more, so the pending
 * block has to know whether the screen under it is still the one the turn was
 * sent from. The id alone cannot answer that: a turn is unnamed until the
 * server names it, and "new chat" is a different screen carrying the same
 * empty id. `switchTick` counts explicit switches, so comparing tokens
 * distinguishes them.
 */
const pendingView = ref(-1);

export const active = computed(() => conversations.value.find((entry) => entry.id === activeID.value) ?? null);
/**
 * Either of the rail's reads came back full, so there may be conversations
 * older than any it holds. Set by refreshList, which is the only place that
 * knows what the server was asked; a row archived or deleted since does not
 * make the reads any less full.
 */
export const railFull = ref(false);
// The loose read came back full: a loose conversation older than every loose
// one held would not be in the rail had it been read again.
let looseFull = false;
// A read started before a move, rename or removal must not restore its old filing.
let listRevision = 0;
export const isEmpty = computed(() => messages.value.length === 0 && !busy.value);
export const stoppable = computed(() => busy.value && controller.value !== null);
/** The streamed block is rendered by the conversation it is being written into. */
export const showPending = computed(() => busy.value && pending.value !== null && pendingView.value === switchTick.value);

/**
 * Read live rather than captured: the settings panel can flip the preference
 * while the transcript is on screen, and the group's permission is the
 * ceiling over it — a stored `true` from before a group lost the capability
 * must not keep showing the line.
 */
export const statsWanted = computed(
  () => currentUser.value?.allow_stats !== false && currentPreferences.value['show_stats'] === true,
);
/**
 * The instance's switch is the ceiling and the reader's own sits under it, the
 * way the timing line's group permission does. The reader's is stored only
 * when they turn it off, so an account that never opened the setting follows
 * the instance.
 */
export const asciiFieldAllowed = computed(() => siteInfo.value.ascii_field !== false);
export const asciiFieldWanted = computed(
  () => asciiFieldAllowed.value && currentPreferences.value['ascii_field'] !== false,
);
export const canDelete = computed(() => currentUser.value?.allow_delete_conversations !== false);
export const canArchive = computed(() => currentUser.value?.allow_archive_conversations !== false);

/**
 * The per-message web search switch. Off on every sign-in: a search sends the
 * question to the operator's search engine, so it is chosen for the message
 * that needs it rather than remembered as a preference.
 */
export const webSearchOn = ref(false);
export const webSearchAvailable = computed(
  () => siteInfo.value.web_search === true && currentModel.value?.supports_system_prompt !== false,
);

/** What the composer and the transcript need to know about the chosen model. */
export const status = computed(() => {
  const model = currentModel.value;
  // A model that cannot reason must not carry a stale toggle: the gateway
  // would drop it, and the chip would be claiming something untrue.
  const canReason = !!model?.supports_reasoning;
  return {
    configured: model !== null,
    vision: !!model?.supports_images,
    reasoningAvailable: canReason,
    reasoningEnabled: canReason && reasoning.value.enabled,
    reasoningEffort: reasoning.value.effort,
    modelID: model?.id ?? '',
    modelUnstable: !!model?.unstable,
  };
});

/** Whether the screen still shows the conversation the running turn is in. */
function watching(): boolean {
  return pendingView.value === switchTick.value;
}

function setFlash(text: string): void {
  flash.value = text;
}

/**
 * What a reader is shown for a request that failed. An ApiError carries text the
 * server wrote for a reader; anything else is a network or runtime failure
 * (`TypeError: Failed to fetch`), whose English is for a developer, so it is
 * logged and the translated generic sentence is shown instead.
 */
export function failureText(error: unknown): string {
  if (error instanceof ApiError) return apiErrorText(error);
  console.warn('chat request failed', error);
  return t('failed');
}

function scrollToEnd(): void {
  scrollTick.value += 1;
}

// --- attachments ----------------------------------------------------------------

// Uploads that have started and not yet landed. They hold a slot each, so two
// picks in a row cannot both see room for the same six pictures.
let pendingUploads = 0;

/**
 * One file at a time rather than in parallel: each is decoded and re-encoded
 * through a canvas, and a handful of large photos at once is enough to lock
 * up the page for a noticeable moment.
 */
export async function addImages(list: FileList | File[] | null): Promise<void> {
  if (busy.value || !status.value.configured) return;

  const files = Array.from(list ?? []).filter((file) => file.type.startsWith('image/'));
  if (!files.length) return;
  // Said rather than silent: the picker and the paste offered this, and a
  // refused picture with no word about it looks like a broken app.
  if (!status.value.vision) {
    setFlash(t('imagesUnsupported'));
    return;
  }

  const room = MAX_IMAGES - attachments.value.length - pendingUploads;
  if (files.length > room) setFlash(t('tooManyImages', { count: MAX_IMAGES }));
  if (room <= 0) return;

  const account = generation;
  for (const file of files) {
    // Checked and counted with no await in between, so no other call can take
    // the last slot between the check and the increment.
    if (attachments.value.length + pendingUploads >= MAX_IMAGES) break;
    pendingUploads += 1;
    try {
      let prepared: PreparedImage;
      try {
        prepared = await prepareImage(file);
      } catch (error) {
        setFlash(error instanceof ImageError && error.kind === 'too-large' ? t('imageTooLarge') : t('imageFailed'));
        continue;
      }
      // Signed out while the picture was decoded: it is not uploaded under the
      // next account's session, which would be the wrong person's file.
      if (account !== generation) {
        URL.revokeObjectURL(prepared.previewURL);
        return;
      }
      try {
        const { attachment } = await uploadAttachment({
          mime: prepared.mime,
          data: prepared.data,
          width: prepared.width,
          height: prepared.height,
        });
        if (account !== generation) {
          URL.revokeObjectURL(prepared.previewURL);
          return;
        }
        attachments.value = [...attachments.value, { ref: attachment, preview: prepared.previewURL }];
      } catch (error) {
        URL.revokeObjectURL(prepared.previewURL);
        setFlash(error instanceof ApiError ? apiErrorText(error) : t('imageFailed'));
      }
    } finally {
      pendingUploads -= 1;
    }
  }
}

export function removeAttachment(index: number): void {
  const entry = attachments.value[index];
  if (!entry) return;
  URL.revokeObjectURL(entry.preview);
  attachments.value = attachments.value.filter((_, at) => at !== index);
}

function clearAttachments(): void {
  for (const entry of attachments.value) URL.revokeObjectURL(entry.preview);
  attachments.value = [];
}

/**
 * Files are folded into the composer's text, which is also why the result is
 * editable before it is sent: the user can see exactly what the model will
 * receive.
 */
export async function addTextFiles(list: FileList | File[] | null): Promise<void> {
  if (busy.value || !status.value.configured) return;

  const account = generation;
  for (const file of Array.from(list ?? [])) {
    if (file.size > MAX_FILE_BYTES) {
      setFlash(t('fileTooLarge'));
      continue;
    }

    let text: string;
    try {
      text = await file.text();
    } catch {
      setFlash(t('imageFailed'));
      continue;
    }
    // The file was read by the account that has since signed out; its text
    // stays out of the next account's draft.
    if (account !== generation) return;

    // A binary file read as text comes back full of replacement characters;
    // sending that wastes tokens and tells the model nothing.
    if (looksBinary(text)) {
      setFlash(t('fileUnsupported'));
      continue;
    }

    // The message the server receives is the whole draft, so a file is cut to
    // what is left after the text already there, not only to its own cap.
    // trimEnd, not /\s*$/: the regex retries from every position in a long run
    // of spaces, which is quadratic on a pasted block of them.
    const existing = draft.value.trimEnd();
    const prefix = existing ? existing.length + 2 : 0;
    const fence = fenceFor(text);
    const frame = (content: string): string =>
      `${file.name}:\n\n${fence}${fenceLanguage(file.name)}\n${content}\n${fence}\n`;
    const room = Math.min(MAX_FILE_CHARS, MAX_MESSAGE_CHARS - prefix - frame('').length);

    let body = text;
    let cut = false;
    if (body.length > room) {
      const keep = room - TRUNCATION_MARK.length;
      if (keep <= 0) {
        setFlash(t('fileTooLarge'));
        continue;
      }
      body = `${body.slice(0, keep)}${TRUNCATION_MARK}`;
      cut = true;
    }

    const block = frame(body);
    draft.value = existing ? `${existing}\n\n${block}` : block;
    setFlash(t(cut ? 'fileTruncated' : 'fileAdded', { name: file.name }));
  }
}

// --- turns ----------------------------------------------------------------------

interface TurnOptions {
  content?: string;
  attachmentIDs?: string[];
  /**
   * The pictures this turn carries, for the optimistic row. Not the composer's
   * staged list: an edit-and-resend carries the message's own pictures.
   */
  sentAttachments?: AttachmentRef[];
  truncateFrom?: string;
  conversationID?: string;
  options?: { search: boolean; modelID: string; reasoning: { enabled: boolean; effort: string }; projectID: string };
}

export const chatChallenge = ref<TurnOptions | null>(null);
export const chatChallengeError = ref('');

/**
 * `unsent` means the server never took the turn: it refused the request before
 * any stream opened. The text is put back into the composer, because nothing
 * was saved and the optimistic row is about to be replaced by the server copy.
 */
export async function runTurn(turn: TurnOptions, turnstile = ''): Promise<'done' | 'challenge' | 'unsent'> {
  if (busy.value || opening.value || !status.value.configured) return 'done';
  recentReasoningID.value = '';
  const account = generation;
  const conversationID = turn.conversationID ?? activeID.value;
  // Read once: the switch can be flipped while the stream is open, and the
  // request and the block under it must agree about what was sent.
  const options = turn.options ?? {
    search: webSearchOn.value && webSearchAvailable.value,
    modelID: status.value.modelID,
    reasoning: { enabled: status.value.reasoningEnabled, effort: status.value.reasoningEffort },
    projectID: conversationID ? '' : pendingProjectID.value,
  };
  // The choice belongs to this message. Clearing it now means the next turn
  // starts from off even while this one is still streaming, which is what
  // makes the switch a per-message choice rather than a hidden preference.
  webSearchOn.value = false;

  // Snapshot before optimistic rewind/append so cancelling a burst challenge
  // restores any truncated transcript messages cleanly.
  const messageSnapshot = messages.value;
  // Optimistic local rewind, so the transcript reacts before the server
  // answers. The server does the same thing to the rows.
  if (turn.truncateFrom) {
    const cut = messages.value.findIndex((message) => message.id === turn.truncateFrom);
    if (cut >= 0) messages.value = messages.value.slice(0, cut);
  }
  if (turn.content || turn.attachmentIDs?.length) {
    const userMessage: Message = {
      id: `local-${Date.now()}`,
      seq: messages.value.length + 1,
      role: 'user',
      content: turn.content ?? '',
      attachments: turn.sentAttachments ?? [],
      created_at: Date.now(),
    };
    markFlying(userMessage.id);
    messages.value = messages.value.concat([userMessage]);
    justSentID.value = userMessage.id;
  }

  busy.value = true;
  editingID.value = '';
  pending.value = {
    answer: '',
    reasoning: '',
    startedAt: Date.now(),
    // The server says when a search starts; until then this is an ordinary
    // wait, and a turn with nothing to search for never claims otherwise.
    search: null,
  };
  // The turn belongs to the screen it was sent from, and to the conversation
  // that screen is showing — which may still be unnamed for one more moment.
  pendingView.value = switchTick.value;
  pendingID.value = conversationID;
  let turnID = conversationID;
  // Read once, here, for both the request and the rail's stub: the reader may
  // point the composer at another folder before the server has answered, and
  // the conversation is in the folder the request named.
  const openingProject = options.projectID;
  setFlash('');
  scrollToEnd();
  // justSentID deliberately stays set for the turn. Clearing it here, in the
  // same tick as the assignment above, meant neither value was ever painted
  // and the sent animation in ChatMessage never played at all. What it names
  // stops being on screen when the screen moves to another conversation or
  // resets, and those are where it is cleared.

  // The turn's own controller: resetChat clears the shared one on sign-out,
  // and this function still has to read its signal afterwards.
  const turnController = new AbortController();
  controller.value = turnController;
  // Set once the server has taken the turn. After that the user message exists
  // on the server, so a failure must not hand the text back to the composer.
  let accepted = false;
  let unsent = false;

  try {
    await sendTurn(
      {
        ...(conversationID ? { conversation_id: conversationID } : {}),
        model_id: options.modelID,
        ...(turn.content ? { content: turn.content } : {}),
        ...(turn.attachmentIDs?.length ? { attachment_ids: turn.attachmentIDs } : {}),
        ...(turn.truncateFrom ? { truncate_from_message_id: turn.truncateFrom } : {}),
        ...(options.search ? { web_search: true } : {}),
        // Only on the turn that opens the conversation. On a later one the
        // server ignores it anyway, and sending a stale one would read as an
        // attempt to move a thread after the fact.
        ...(openingProject ? { project_id: openingProject } : {}),
        reasoning: options.reasoning,
        ...(turnstile ? { turnstile } : {}),
      },
      {
        onStart: (payload) => {
          if (account !== generation) return;
          accepted = true;
          turnID = payload.conversation_id;
          pendingID.value = turnID;
          // Adopting the new id is how the first message of a conversation
          // lands in it — but only if the reader is still on the screen that
          // sent it. Having wandered off, being pulled back is not a fix.
          if (!activeID.value && watching()) activeID.value = turnID;
          upsertConversationStub(payload.conversation_id, payload.title, openingProject);
        },
        onSearch: (payload) => {
          // Only the turn's own screen should say what it is waiting on.
          // A search event that arrives after sign-out belongs to the account
          // that left, the same as a delta does.
          if (account !== generation || !watching() || !pending.value) return;
          if (payload.searching) {
            pending.value = { ...pending.value, search: { state: 'searching', count: 0 } };
            return;
          }
          const count = Number(payload.results) || 0;
          pending.value = {
            ...pending.value,
            search: {
              state: payload.failed ? 'failed' : count > 0 ? 'found' : 'empty',
              count,
            },
          };
        },
        onDelta: (text) => { if (account === generation) bufferDelta(text); },
        onReasoning: (text) => { if (account === generation) bufferDelta('', text); },
        onDone: (payload) => {
          if (account !== generation) return;
          // A notice about this turn is only readable where the turn is. Said
          // over a conversation the reader switched to, it would be about
          // something they cannot see.
          if (!watching()) return;
          recentReasoningID.value = payload.message_id;
          if (payload.stream_fallback) setFlash(t('streamFallback', { reason: payload.stream_fallback }));
          else if (payload.stopped) setFlash(t('stopped'));
        },
        onError: (payload) => {
          if (account !== generation) return;
          // An error before `start` can only be the server rolling back its own
          // opening transaction, so nothing was saved and the text can go back
          // to the composer, as a refused request does.
          if (!accepted) unsent = true;
          // Not lost when the reader is elsewhere: the server writes an error
          // row, so opening the conversation shows what went wrong.
          // The server's sentence is English and is only the fallback: a code the
          // interface has a reader's version of is shown in the reader's language.
          if (watching()) setFlash(storedErrorText(payload.code, payload.message));
        },
      },
      turnController.signal,
    );
  } catch (error) {
    if (account === generation && !turnController.signal.aborted) {
      if (error instanceof ApiError &&
          (error.code === 'chat_challenge_required' || error.code === 'challenge_failed' ||
           error.code === 'challenge_unavailable')) {
        // The server rejects before creating a turn. Restore the pre-turn
        // snapshot so solving or cancelling the challenge neither duplicates
        // optimistic text nor loses truncated messages.
        if (watching()) {
          messages.value = messageSnapshot;
          chatChallenge.value = { ...turn, conversationID, options };
          chatChallengeError.value = error.code === 'chat_challenge_required' ? '' : error.message;
        }
      } else {
        // If the server refused before `start` with an HTTP error, nothing was
        // taken on a new conversation, so hand the draft back to the composer.
        // A dropped connection (status === 0) may have already been committed
        // on the server, so let the reload path confirm rather than duplicating.
        if (!accepted && error instanceof ApiError && error.status > 0) unsent = true;
        if (watching()) setFlash(failureText(error));
      }
    }
  } finally {
    if (account === generation) settleDeltas();
    if (controller.value === turnController) controller.value = null;
  }
  // What the reader was looking at when the stream ended. Read after
  // settleDeltas so the last buffered text is in it.
  const partial = pending.value;
  const stoppedWithText = turnController.signal.aborted &&
    !!(partial?.answer.trim() || partial?.reasoning.trim());

  // A sign-out ended this turn: resetChat already cleared the transcript, the
  // busy flag and the pending block, and the next account may have started a
  // turn of its own since. Nothing here may touch that.
  if (account !== generation) return 'done';

  try {
    // Keep the streamed block on screen until the saved row is ready. Clearing
    // it before the read left an empty answer for the duration of that request.
    // Only reload the conversation that owns this turn: the reader may have
    // moved on while it was streaming.
    if (activeID.value === turnID) {
      if (stoppedWithText) await reloadUntilSaved(turnID);
      else await reloadActive();
      if (account === generation) scrollToEnd();
    }
  } finally {
    if (account === generation) {
      busy.value = false;
      pending.value = null;
      pendingID.value = '';
    }
  }
  if (account !== generation) return 'done';
  void refreshList();
  if (chatChallenge.value) return 'challenge';
  if (unsent) {
    if (turn.content) draft.value = draft.value.trim() ? `${turn.content}\n\n${draft.value}` : turn.content;
    return 'unsent';
  }
  return 'done';
}

/** Drops the composer's staged pictures that a turn carried, and no others. */
function releaseAttachments(ids: string[]): void {
  const sent = new Set(ids);
  for (const entry of attachments.value) {
    if (sent.has(entry.ref.id)) URL.revokeObjectURL(entry.preview);
  }
  // A picture whose upload finished while the turn was streaming was not part
  // of it, and stays staged for the next message.
  attachments.value = attachments.value.filter((entry) => !sent.has(entry.ref.id));
}

export async function submit(): Promise<void> {
  // Refused before the draft is taken: runTurn would refuse it too, and the
  // text and pictures would go with nothing sent.
  if (busy.value || opening.value || !status.value.configured) return;

  const text = draft.value.trim();
  const staged = attachments.value.map((entry) => entry.ref);
  const ids = staged.map((ref) => ref.id);
  if (!text && !ids.length) return;

  draft.value = '';
  const account = generation;
  const result = await runTurn({ content: text, attachmentIDs: ids, sentAttachments: staged });
  if (account !== generation) return;

  // A challenge keeps the text and the pictures for when it is solved, and a
  // refused turn keeps them in the composer for another try.
  if (result !== 'done') return;
  releaseAttachments(ids);
}

export async function completeChatChallenge(token: string): Promise<void> {
  const turn = chatChallenge.value;
  if (!turn || !token) return;
  chatChallenge.value = null;
  chatChallengeError.value = '';
  const account = generation;
  const result = await runTurn(turn, token);
  if (account !== generation) return;
  if (result !== 'done') return;
  releaseAttachments(turn.attachmentIDs ?? []);
}

export function cancelChatChallenge(): void {
  const turn = chatChallenge.value;
  if (turn?.content && !draft.value.trim()) draft.value = turn.content;
  chatChallenge.value = null;
  chatChallengeError.value = '';
}

/**
 * Aborting the fetch closes the connection, which cancels the server's
 * request context, which cancels the provider call. One line, and the
 * upstream stops billing.
 */
export function stop(): void {
  controller.value?.abort();
}

// --- conversations ---------------------------------------------------------------

/**
 * A conversation a turn has just opened inside a folder. The folder's list is
 * read separately from the rail's, and a collapsed folder reads nothing, so
 * this is how the folder hears it should open and read itself — or the
 * conversation being written into would have no row anywhere in the rail.
 */
export const lastOpenedInFolder = ref<{ id: string; projectID: string; seq: number } | null>(null);

// The project is the one the turn opened the conversation in. Without it a
// conversation started inside a folder sat among the loose ones until the
// list was read again at the end of the turn.
function upsertConversationStub(id: string, title: string, projectID: string): void {
  listRevision += 1;
  const existing = conversations.value.find((entry) => entry.id === id);
  if (existing) {
    if (title) existing.title = title;
    return;
  }
  if (projectID) {
    lastOpenedInFolder.value = { id, projectID, seq: (lastOpenedInFolder.value?.seq ?? 0) + 1 };
    // The folder's count is the server's, and the server has just added one.
    void refreshProjects().catch(() => {});
  }
  conversations.value = [{
    id,
    ...(projectID ? { project_id: projectID } : {}),
    title,
    model_id: status.value.modelID,
    pinned: false,
    message_count: 0,
    created_at: Date.now(),
    updated_at: Date.now(),
  }, ...conversations.value];
}

/** The server's order for a list of conversations: pinned first, then newest, then id. */
function railOrder(a: Conversation, b: Conversation): number {
  if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
  if (a.updated_at !== b.updated_at) return b.updated_at - a.updated_at;
  return a.id < b.id ? 1 : a.id > b.id ? -1 : 0;
}

/**
 * Two reads, merged. The newest conversations of every kind are what the
 * search and the header need; the newest loose ones are what the loose list
 * draws. One read of the newest alone left the loose list empty for an
 * account whose latest conversations were all filed, with older loose ones
 * reachable from nowhere.
 */
export async function refreshList(): Promise<void> {
  const account = generation;
  const revision = ++listRevision;
  try {
    const [{ conversations: newest }, { conversations: loose }] = await Promise.all([
      listConversations({ limit: RAIL_LIMIT }),
      listConversations({ limit: RAIL_LIMIT, project_id: '' }),
    ]);
    if (account !== generation || revision !== listRevision) return;
    const merged = new Map<string, Conversation>();
    for (const entry of [...newest, ...loose]) if (!merged.has(entry.id)) merged.set(entry.id, entry);
    conversations.value = [...merged.values()].sort(railOrder);
    looseFull = loose.length >= RAIL_LIMIT;
    railFull.value = newest.length >= RAIL_LIMIT || looseFull;
  } catch {
    // The rail is a convenience; a failed refresh leaves the last copy.
  }
}

/**
 * Returns false when the read failed, so a caller that left the previous rows
 * up while it waited knows they are not this conversation's.
 *
 * A token is passed only by `openConversation`, where two reads of the same
 * conversation can overlap. `runTurn`'s reloads have no token because there is
 * never more than one of them for the turn that is finishing. The account
 * generation is part of the same check: a read that outlives a sign-out must
 * not write into the next account's transcript.
 */
async function reloadActive(token?: number): Promise<boolean> {
  const account = generation;
  const id = activeID.value;
  const mine = (): boolean =>
    account === generation && activeID.value === id && (token === undefined || token === openRead);
  if (!id) {
    messages.value = [];
    return true;
  }
  try {
    const { messages: list, conversation } = await getConversation(id);
    // Switching no longer waits for a turn, so a reload can land after the
    // reader has moved on. Rows belong to the conversation they were read
    // from, never to whatever happens to be on screen when they arrive.
    if (!mine()) return true;
    messages.value = list;
    // Mirrored so the project rail marks the project the open thread lives
    // in. It cannot move the thread: runTurn sends it only on the turn that
    // opens a conversation, and leaving this screen for a new chat resets it.
    if (conversation) pendingProjectID.value = conversation.project_id || '';
    return true;
  } catch (error) {
    if (!mine()) return false;
    if (error instanceof ApiError && error.status === 404) {
      dropActive();
      return false;
    }
    // The transcript is empty after a failure, which reads as a conversation
    // with nothing in it. Said only while the reader is still on it: a failure
    // for a conversation they have left is not theirs to see.
    setFlash(failureText(error));
    return false;
  }
}

/**
 * A stopped answer is saved by the server after the connection that asked for
 * it has closed, and the client gets no signal when that write lands, so read
 * until the row shows up. The schedule is bounded (about 2.2 s): past it the
 * composer is released anyway, rather than held on a save that never comes.
 */
async function reloadUntilSaved(id: string): Promise<void> {
  const account = generation;
  for (const delay of [0, 150, 300, 600, 1200]) {
    if (delay) await new Promise((resolve) => setTimeout(resolve, delay));
    if (account !== generation || activeID.value !== id) return;
    await reloadActive();
    if (account !== generation || activeID.value !== id) return;
    if (messages.value[messages.value.length - 1]?.role === 'assistant') return;
  }
}

/**
 * Reading is not blocked by writing: a turn keeps streaming into its own
 * conversation while the reader goes through another one. There is still only
 * one turn at a time — the composer stays busy until it ends — but waiting for
 * an answer is no longer waiting to look at anything else.
 */
export async function openConversation(id: string): Promise<void> {
  // Selecting the conversation already on screen changes nothing. Clearing the
  // transcript here blanked it for a reload, and a double-click on a row (which
  // is how a rename starts) selects it twice. An empty transcript is still
  // loaded, so a failed read can be tried again by selecting it — unless it is
  // already being read, in which case a second click has nothing to add.
  if (id && id === activeID.value && (messages.value.length > 0 || openingID.value === id)) {
    historyOpen.value = false;
    return;
  }
  const read = ++openRead;
  // A different conversation starts with the search switch off; the choice
  // made in the previous thread does not carry into the next one.
  webSearchOn.value = false;
  chatChallenge.value = null;
  activeID.value = id;
  openingID.value = id;
  editingID.value = '';
  justSentID.value = '';
  recentReasoningID.value = '';
  historyOpen.value = false;
  resetFlightState();
  // The streamed block belongs to the conversation that sent it, so leaving
  // that conversation detaches it at once — the rows stay, but the answer
  // being written into somewhere the reader has left does not.
  if (id !== pendingID.value) pendingView.value = -1;
  // The previous rows stay up while the next conversation is read. Clearing
  // them here emptied the column to the greeting and moved the composer to the
  // middle of it, so opening a conversation from the rail flashed the empty
  // page (and its layout move) before the transcript arrived.
  let loaded: boolean;
  try {
    loaded = await reloadActive(read);
  } finally {
    // Whatever ended the read — its answer, a later switch, a new chat, the
    // conversation going — this one no longer holds the composer. Only the
    // newest read may release it: an older one can finish after the reader has
    // left and come back, and clearing it then would open the composer over a
    // transcript that is still being replaced.
    if (openingID.value === id && read === openRead) openingID.value = '';
  }
  // The reader moved on while this conversation was being read, or a newer
  // read of this same conversation owns it now: the later switch owns the
  // rise, the scroll and the streamed block.
  if (activeID.value !== id || read !== openRead) return;
  // A read that failed must not leave the previous thread's rows under this
  // conversation's name. Keep activeID pointed at this thread so clicking it
  // again retries loading it.
  if (!loaded) messages.value = [];
  // The rise belongs to the conversation it introduces, so it starts when the
  // rows are on screen rather than while the read is still out.
  switchTick.value += 1;
  // Coming back to the conversation that is still writing re-attaches the
  // streamed block: it is the same turn, on screen again.
  if (id && id === pendingID.value) pendingView.value = switchTick.value;
  scrollToEnd();
}

export function startNewConversation(): void {
  leaveForNewConversation('');
}

export function startProjectConversation(projectID: string): void {
  leaveForNewConversation(projectID);
}

/**
 * The one way to an empty composer, so "new chat" and "new chat in a project"
 * cannot drift apart: they differ only in where the next conversation opens.
 */
function leaveForNewConversation(projectID: string): void {
  webSearchOn.value = false;
  chatChallenge.value = null;
  restorePreferences(true);
  activeID.value = '';
  pendingProjectID.value = projectID;
  messages.value = [];
  editingID.value = '';
  justSentID.value = '';
  recentReasoningID.value = '';
  historyOpen.value = false;
  resetFlightState();
  // A running turn already holds its own copy of what it sent, so this drops
  // only what is still staged in the composer — and nothing can be staged
  // while a turn is running.
  clearAttachments();
  switchTick.value += 1;
}

/**
 * The open conversation stopped existing for this reader — archived, deleted,
 * or gone on the server. Not a switch: no rise, and the composer keeps what is
 * staged in it. But a turn still streaming into that conversation must stop
 * drawing here, or its block keeps writing over the blank screen until the
 * turn ends. Detaching the view does that and nothing else; the turn still
 * finishes, and the server still saves it.
 */
function dropActive(): void {
  activeID.value = '';
  messages.value = [];
  if (watching()) pendingView.value = -1;
}

/**
 * The conversation whose title is being edited in its row. One for both lists,
 * so starting a rename in one row ends any other, wherever it was begun.
 */
export const renamingID = ref('');

/**
 * Saves the title typed into a row. Ending the edit comes first: the field
 * goes as it is submitted, and a blur from its going must find nothing left to
 * submit. An emptied field or an unchanged title is a cancel, not a request.
 * The new title shows at once, since the field it was typed into has already
 * closed; a refusal puts the old one back and says why.
 */
export async function rename(conversation: Conversation, next: string): Promise<void> {
  if (renamingID.value !== conversation.id) return;
  renamingID.value = '';
  const title = next.trim();
  if (!title || title === conversation.title) return;
  // The rail and the header read their own copies, which are not the objects
  // a project row was given, so the rail's entry is renamed as well.
  const listed = conversations.value.find((entry) => entry.id === conversation.id);
  const before = conversation.title;
  const listedBefore = listed?.title;
  listRevision += 1;
  conversation.title = title;
  if (listed) listed.title = title;
  try {
    const { conversation: updated } = await renameConversation(conversation.id, title);
    listRevision += 1;
    conversation.title = updated.title;
    if (listed) listed.title = updated.title;
  } catch (error) {
    // Only undo what this rename wrote: a later rename made while this one
    // was in flight owns the title now, and its own outcome decides it.
    if (conversation.title === title) conversation.title = before;
    if (listed && listedBefore !== undefined && listed.title === title) listed.title = listedBefore;
    setFlash(failureText(error));
  }
}

export async function togglePinned(conversation: Conversation): Promise<void> {
  const account = generation;
  try {
    const { conversation: updated } = await pinConversation(conversation.id, !conversation.pinned);
    if (account !== generation) return;
    conversation.pinned = updated.pinned;
    await refreshList();
  } catch (error) {
    if (account === generation) setFlash(failureText(error));
  }
}

/** True only when the server accepted it and the rail has been updated. */
export async function archiveConversation(conversation: Conversation): Promise<boolean> {
  try {
    await archiveConversationApi(conversation.id, true);
  } catch (error) {
    setFlash(failureText(error));
    return false;
  }
  listRevision += 1;
  conversations.value = conversations.value.filter((entry) => entry.id !== conversation.id);
  if (activeID.value === conversation.id) dropActive();
  setFlash(t('archiveSuccess'));
  return true;
}

// Resolves to whether the conversation left the archive. The failure is also a
// flash, but a caller that drops the row from its own list needs the answer, not
// the message on screen.
export async function unarchiveConversation(id: string): Promise<boolean> {
  try {
    await archiveConversationApi(id, false);
    await refreshList();
    setFlash(t('unarchiveSuccess'));
    return true;
  } catch (error) {
    setFlash(failureText(error));
    return false;
  }
}

/** True only when the server deleted it and the rail has been updated. */
export async function removeConversation(conversation: Conversation): Promise<boolean> {
  try {
    await deleteConversation(conversation.id);
  } catch (error) {
    setFlash(failureText(error));
    return false;
  }
  listRevision += 1;
  conversations.value = conversations.value.filter((entry) => entry.id !== conversation.id);
  if (activeID.value === conversation.id) dropActive();
  return true;
}

// --- filing into folders ------------------------------------------------------
//
// A folder is a project on the server. Filing is one PATCH, and nothing on
// screen moves until it has been answered: a refused move must leave every
// list as it was, and the only way to be sure of that is not to have changed
// any of them yet.

/**
 * The last move the server accepted. The folders hold lists of their own,
 * read separately from the rail's, and this is how they hear that a row left
 * one of them or arrived in another — including a conversation too old to be
 * in the rail, whose move changes nothing the rail holds. `from` is the
 * folder the caller saw it in, '' for none or not known.
 */
export const lastMove = ref<{ id: string; projectID: string; from: string; seq: number } | null>(null);

/**
 * True only when the server filed it and every list has been told. `from` is
 * where the caller's row was, for a conversation the rail does not hold; the
 * rail's own copy says where it was when it has one.
 */
export async function moveConversation(conversationID: string, projectID: string, from = ''): Promise<boolean> {
  const account = generation;
  let updated: Conversation;
  try {
    ({ conversation: updated } = await moveConversationApi(conversationID, projectID));
  } catch (error) {
    if (account === generation) setFlash(failureText(error));
    return false;
  }
  if (account !== generation) return false;
  listRevision += 1;
  const filed = updated.project_id || '';
  const listed = conversations.value.find((entry) => entry.id === conversationID);
  const left = listed ? listed.project_id || '' : from;
  if (listed) {
    listed.project_id = filed;
  } else if (!filed) {
    // Out of a folder and into the loose list: the rail is in the server's
    // order, so it is placed there, and left out when the loose read was full
    // and it sorts after everything held — it would not be in the rail had
    // the rail been read again.
    const at = conversations.value.findIndex((entry) => railOrder(updated, entry) < 0);
    if (at >= 0) conversations.value.splice(at, 0, updated);
    else if (!looseFull) conversations.value.push(updated);
  }
  // The open conversation is the composer's folder, as reloadActive mirrors it.
  if (activeID.value === conversationID) pendingProjectID.value = filed;
  lastMove.value = { id: conversationID, projectID: filed, from: left, seq: (lastMove.value?.seq ?? 0) + 1 };
  // The counts are the server's, which include archived conversations the
  // client never lists. A failed read leaves the old counts; the move itself
  // has happened, so it is not reported as a failure.
  void refreshProjects().catch(() => {});
  return true;
}

/**
 * A deleted folder keeps its conversations, which the server takes out of it.
 * The rail's copies still name it, and would otherwise be filed under a
 * folder that no longer exists — in no list at all — until the next read.
 */
export function releaseConversations(projectID: string): void {
  listRevision += 1;
  for (const entry of conversations.value) {
    if (entry.project_id === projectID) entry.project_id = '';
  }
  // Deleted folders can hold older rows the rail has never cached.
  void refreshList();
}

/** The type a dragged row carries. A file has its own, so the rail can tell them apart. */
export const CONVERSATION_DRAG_TYPE = 'application/x-arc-conversation';

interface DraggedConversation { id: string; projectID: string }

/**
 * The row being dragged. A dragover cannot read what is being dragged, only
 * its types, so this is what lets a folder decline the conversation already
 * in it rather than light up for a drop that would do nothing.
 */
export const draggedConversation = ref<DraggedConversation | null>(null);

/**
 * Where a drop would land, for the highlight: a folder's id, '' for the loose
 * list, null for nowhere. One for the whole rail, so two targets can never be
 * lit at once.
 */
export const dropTarget = ref<string | null>(null);

export function startConversationDrag(event: DragEvent, conversation: Conversation): void {
  const transfer = event.dataTransfer;
  if (!transfer) return;
  const projectID = conversation.project_id || '';
  // Only the custom type, never text/plain: with text on it, a row dropped on
  // the composer would type its JSON into the draft.
  transfer.setData(CONVERSATION_DRAG_TYPE, JSON.stringify({ id: conversation.id, project_id: projectID }));
  transfer.effectAllowed = 'move';
  draggedConversation.value = { id: conversation.id, projectID };
}

export function endConversationDrag(): void {
  draggedConversation.value = null;
  dropTarget.value = null;
}

/**
 * Whether a drag over a target that files into `projectID` may drop there,
 * marking it as the target when it may. The caller prevents the default only
 * on true, which is what tells the browser this is a place to drop.
 */
export function offerConversationDrop(event: DragEvent, projectID: string): boolean {
  const types = event.dataTransfer?.types;
  if (!types || Array.prototype.indexOf.call(types, CONVERSATION_DRAG_TYPE) === -1) return false;
  // A drag begun in another tab has the type but not the ref; it is let
  // through, and the drop reads what it carries and decides there.
  const dragged = draggedConversation.value;
  if (dragged && dragged.projectID === projectID) {
    // Whatever was lit is behind the pointer now, and letting go here does
    // nothing, so nothing may stay lit.
    dropTarget.value = null;
    return false;
  }
  event.preventDefault();
  if (event.dataTransfer) event.dataTransfer.dropEffect = 'move';
  dropTarget.value = projectID;
  return true;
}

/** Files the row a drop carries into `projectID`; a drop where it already is does nothing. */
export async function dropConversation(event: DragEvent, projectID: string): Promise<void> {
  const raw = event.dataTransfer?.getData(CONVERSATION_DRAG_TYPE) ?? '';
  if (!raw) return;
  event.preventDefault();
  // The source row may be gone by the time its dragend would fire — it leaves
  // the list it was dropped out of — so the drag ends here as well.
  endConversationDrag();
  let id = '';
  let from = '';
  try {
    const parsed = JSON.parse(raw) as { id?: unknown; project_id?: unknown };
    if (typeof parsed.id === 'string') id = parsed.id;
    if (typeof parsed.project_id === 'string') from = parsed.project_id;
  } catch {
    return;
  }
  if (!id) return;
  // The rail's copy is newer than what the drag carried when it has one.
  const listed = conversations.value.find((entry) => entry.id === id);
  if (listed) from = listed.project_id || '';
  if (from === projectID) return;
  await moveConversation(id, projectID, from);
}

export async function clearEverything(): Promise<void> {
  if (!conversations.value.length) return;
  const account = generation;
  try {
    await deleteAllConversations();
  } catch (error) {
    // A failure that comes back after sign-out is the account that left's.
    if (account === generation) setFlash(failureText(error));
    return;
  }
  // Signed out while the delete was in flight. Whoever is signed in now may hold
  // a rail that predates the delete (the same account's sign-in read can), so it
  // is read again rather than cleared.
  if (account !== generation) {
    if (currentUser.value) void refreshList();
    return;
  }
  listRevision += 1;
  conversations.value = [];
  railFull.value = false;
  looseFull = false;
  activeID.value = '';
  messages.value = [];
}

/**
 * Clears everything one account left on screen: the open conversation, the
 * draft, what is staged, the project it was pointed into, and a turn that is
 * still streaming. Leaving the chat mid-generation aborts the turn; the server
 * still saves whatever streamed before that.
 */
export function resetChat(): void {
  generation += 1;
  controller.value?.abort();
  controller.value = null;
  // Deltas buffered for the turn being cut off must not land in the pending
  // block of whichever turn runs next.
  if (frame) cancelAnimationFrame(frame);
  frame = 0;
  bufferedAnswer = '';
  bufferedReasoning = '';
  // Whatever the cut-off turn still reports is for a screen that is gone.
  pendingView.value = -1;
  resetFlightState();
  clearAttachments();
  listRevision += 1;
  conversations.value = [];
  railFull.value = false;
  looseFull = false;
  messages.value = [];
  activeID.value = '';
  openingID.value = '';
  pendingProjectID.value = '';
  editingID.value = '';
  justSentID.value = '';
  recentReasoningID.value = '';
  historyOpen.value = false;
  draft.value = '';
  webSearchOn.value = false;
  flash.value = '';
  chatChallenge.value = null;
  chatChallengeError.value = '';
  pending.value = null;
  pendingID.value = '';
  busy.value = false;
  endConversationDrag();
  lastMove.value = null;
  lastOpenedInFolder.value = null;
  renamingID.value = '';
  suggestions.value = pickSuggestions(SUGGESTIONS_SHOWN);
}

// session.ts cannot import this module, which imports it, so the store
// registers its own reset and every sign-out runs it.
onSignOut(resetChat);

export { setFlash };

// --- odds and ends ----------------------------------------------------------------

function pickSuggestions(count: number): Array<(typeof SUGGESTION_KEYS)[number]> {
  const pool = [...SUGGESTION_KEYS];
  const picked: Array<(typeof SUGGESTION_KEYS)[number]> = [];
  while (picked.length < count && pool.length) {
    picked.push(pool.splice(Math.floor(Math.random() * pool.length), 1)[0]!);
  }
  return picked;
}

/**
 * A fence one backtick longer than any run that starts a line of the file.
 * A file with its own three-backtick line would close the wrapper early, and
 * everything after it would be read as prose.
 */
function fenceFor(body: string): string {
  let longest = 2;
  for (const match of body.matchAll(/^[ \t]*(`+)/gm)) longest = Math.max(longest, match[1]!.length);
  return '`'.repeat(longest + 1);
}

/** The fence language, so a code file arrives highlighted rather than as prose. */
function fenceLanguage(name: string): string {
  const extension = name.slice(name.lastIndexOf('.') + 1).toLowerCase();
  const known: Record<string, string> = {
    ts: 'ts', tsx: 'tsx', js: 'js', jsx: 'jsx', go: 'go', rs: 'rust', py: 'python',
    rb: 'ruby', java: 'java', kt: 'kotlin', c: 'c', h: 'c', cc: 'cpp', cpp: 'cpp',
    hpp: 'cpp', cs: 'csharp', php: 'php', swift: 'swift', sh: 'bash', bash: 'bash',
    zsh: 'bash', ps1: 'powershell', sql: 'sql', json: 'json', jsonl: 'json',
    yaml: 'yaml', yml: 'yaml', toml: 'toml', xml: 'xml', html: 'html', css: 'css',
    md: 'markdown', markdown: 'markdown', csv: 'csv', tsv: 'csv',
  };
  // A file named `x.constructor` or `x.__proto__` would otherwise read
  // Object's own members as a language tag.
  return Object.hasOwn(known, extension) ? known[extension]! : '';
}

/**
 * A file the browser decoded as UTF-8 but that was never text shows up as a
 * run of replacement characters. A handful is a mangled accent; a fifth of
 * the file is a binary.
 */
function looksBinary(text: string): boolean {
  if (!text) return false;
  const sample = text.slice(0, 4096);
  let suspicious = 0;
  for (const char of sample) {
    const code = char.codePointAt(0)!;
    if (code === 0xfffd || code === 0 || (code < 9 && code !== 0)) suspicious++;
  }
  return suspicious / sample.length > 0.05;
}

export type { StringKey };
