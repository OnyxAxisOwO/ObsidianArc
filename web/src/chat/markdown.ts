// A small GitHub-flavoured-Markdown renderer for the transcript.
//
// It exists instead of a library because the input is model output — text a
// prompt-injected document or a hostile page could have influenced — and
// because a renderer is one of the few places where a dependency's next
// version can turn into an XSS bug in this one.
//
// The property that matters: it never produces an HTML string. parse() turns
// markdown into a plain token tree, render() walks that tree building
// elements, and every piece of text lands in textContent. There is no
// innerHTML path for a payload to travel down, which is not something a
// regex-based markdown-to-HTML converter can offer.
//
// Two deliberate narrowings versus real GFM:
//   - Images render as a link, never an <img>. A model that emitted
//     ![](https://tracker/x.png) would otherwise turn every reader of the
//     transcript into a beacon hit.
//   - Only http(s) and mailto links survive. Everything else — javascript:,
//     data:, bare relative paths that mean nothing here — renders as its own
//     literal text.

import { t } from '@/composables/useI18n';
import { copyToClipboard } from '@/lib/clipboard';
import { safeHref } from '@/lib/safe-href';
import { IconCheck, IconCopy, IconDownload, iconElement, type OaIcon } from '../icons';
import { describeCode, type CodeLanguage } from './code';

// Re-exported because the transcript and the settings screens have always
// imported them from here, and their tests spy on this module's copy.
export { copyToClipboard, safeHref };

// The LaTeX renderer is a fifth of this file's weight and most conversations
// never contain a formula, so it arrives as a chunk of its own, requested by
// the first math node anyone actually renders.
//
// Until it lands, a formula renders as its own source text — which is exactly
// what math.ts falls back to for a formula it cannot parse — and every element
// that drew one is painted again once it is here. renderInto is the only way
// in, so remembering which elements those were costs one map entry for the
// length of a single round trip.
type MathRenderer = typeof import('./math');

let math: MathRenderer | null = null;
let arriving: Promise<void> | null = null;
const awaitingMath = new Map<Element, string>();
let drewPlaceholder = false;

function mathRenderer(): MathRenderer | null {
  if (math) return math;
  arriving ??= import('./math')
    .then((module) => {
      math = module;
      const pending = [...awaitingMath];
      awaitingMath.clear();
      for (const [element, text] of pending) renderInto(element, text);
    })
    // A chunk that did not arrive leaves the formula as its own source text,
    // which is readable. Clearing the handle either way is what lets the next
    // formula ask again, instead of one failed fetch deciding for the rest of
    // the page's life. Elements still in the document stay recorded, because a
    // later attempt that succeeds is what repaints them; only detached ones are
    // let go, so their message subtrees are not kept alive for the life of the
    // page.
    .catch(() => {
      for (const element of [...awaitingMath.keys()]) {
        if (!element.isConnected) awaitingMath.delete(element);
      }
    })
    .finally(() => {
      arriving = null;
    });
  return null;
}

function mathSource(latex: string, display: boolean): HTMLElement {
  drewPlaceholder = true;
  const node = document.createElement(display ? 'div' : 'span');
  node.textContent = latex;
  return node;
}

const ESCAPABLE = '\\`*_{}[]()#+-.!~>|$';
const FENCE_RE = /^ {0,3}(`{3,}|~{3,})[ \t]*([^`\s]*)(?:[ \t]+[^\n]*)?[ \t]*$/;
const MATH_BLOCK_FENCE = /^ {0,3}(?:\$\$|\\\[)[ \t]*$/;
const MATH_BLOCK_CLOSE = /^ {0,3}(?:\$\$|\\\])[ \t]*$/;
const MATH_SINGLE_RE = /^ {0,3}(?:\$\$([^\n]+?)\$\$|\\\[([^\n]+?)\\\])[ \t]*$/;
const HR_RE = /^ {0,3}([-*_])[ \t]*(?:\1[ \t]*){2,}$/;
const QUOTE_RE = /^ {0,3}> ?(.*)$/;
const ITEM_RE = /^(\s*)([-*+]|\d{1,9}[.)])[ \t]+(.*)$/;
const TABLE_DIVIDER_RE = /^ {0,3}\|?[ \t]*:?-+:?[ \t]*(\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$/;
const SAFE_LANG_RE = /^[a-z0-9][a-z0-9+#-]{0,19}$/i;

type Inline =
  | { type: 'text'; value: string }
  | { type: 'br' }
  | { type: 'codespan'; value: string }
  | { type: 'link'; href: string; children: Inline[] }
  | { type: 'strong' | 'em' | 'del' | 'span'; children: Inline[] }
  | { type: 'math'; value: string; display: boolean };

type Block =
  | { type: 'paragraph'; children: Inline[] }
  | { type: 'heading'; level: number; children: Inline[] }
  | { type: 'code'; lang: string; text: string }
  | { type: 'blockquote'; children: Block[] }
  | { type: 'list'; ordered: boolean; start: number; items: Block[][] }
  | { type: 'table'; align: string[]; header: Inline[][]; rows: Inline[][][] }
  | { type: 'hr' }
  | { type: 'math'; text: string };

// --- inline ------------------------------------------------------------------

function matchLink(text: string): { length: number; node: Inline } | null {
  const match = /^(!?)\[((?:[^[\]\\]|\\.)*)\]\([ \t]*<?((?:[^\s<>()]|\([^\s<>()]*\))*)>?(?:[ \t]+"[^"]*")?[ \t]*\)/.exec(text);
  if (!match) return null;

  const label = (match[2] ?? '').replace(/\\(.)/g, '$1');
  const href = safeHref(match[3] ?? '');
  const children = parseInline(label);
  const kids = children.length ? children : [{ type: 'text' as const, value: label }];

  // An image keeps its alt text and becomes an ordinary link; a link whose
  // target was rejected keeps its label and becomes plain text.
  return {
    length: match[0].length,
    node: href ? { type: 'link', href, children: kids } : { type: 'span', children: kids },
  };
}

function isWordChar(char: string | undefined): boolean {
  return !!char && /[\w一-鿿]/.test(char);
}

interface CodeSpan {
  value: string;
  end: number;
}

// Where a code span closes, without rescanning the paragraph for each opener.
//
// An opener of k backticks closes at the first later run of exactly k, and
// the longest opener that finds one wins. That is what the span regex this
// replaces, /^(`+)([\s\S]*?[^`])\1(?!`)/, chose. It was retried from every
// backtick, each attempt scanning to the end of the paragraph, so an unclosed
// run of r backticks cost about r² times the paragraph length. Here every run
// is looked at once, from the right.
function codeSpanFinder(source: string): (index: number) => CodeSpan | null {
  const starts: number[] = [];
  const lengths: number[] = [];
  for (let at = source.indexOf('`'); at !== -1; ) {
    let end = at + 1;
    while (source[end] === '`') end += 1;
    starts.push(at);
    lengths.push(end - at);
    at = source.indexOf('`', end);
  }

  // closers[run][r - 1]: for an opener with r backticks from its position to
  // the end of its run, the run it closes at, or -1. Working right to left,
  // leftmost[k] is the closest run of length k so far, which is the first one
  // an opener to the left meets.
  let longest = 0;
  for (const length of lengths) longest = Math.max(longest, length);
  const leftmost: number[] = new Array<number>(longest + 1).fill(-1);
  const closers: number[][] = new Array<number[]>(starts.length);
  for (let run = starts.length - 1; run >= 0; run -= 1) {
    const length = lengths[run]!;
    const row: number[] = new Array<number>(length);
    let best = -1;
    for (let r = 1; r <= length; r += 1) {
      // The longest closer no longer than r: r itself when some run has it,
      // otherwise whatever the next shorter count found.
      if (leftmost[r] !== -1) best = leftmost[r]!;
      row[r - 1] = best;
    }
    closers[run] = row;
    leftmost[length] = run;
  }

  // Openers only ever move right, so the run they sit in only moves right too.
  let cursor = 0;
  return (index) => {
    while (cursor < starts.length && starts[cursor]! + lengths[cursor]! <= index) cursor += 1;
    const row = closers[cursor];
    if (!row) return null;
    const left = starts[cursor]! + lengths[cursor]! - index;
    const closer = row[left - 1];
    if (closer === undefined || closer < 0) return null;
    const closeAt = starts[closer]!;
    const k = lengths[closer]!;
    return {
      value: source.slice(index + k, closeAt).replace(/^ ([\s\S]*) $/, '$1'),
      end: closeAt + k,
    };
  };
}

type Marker = '~~' | '**' | '__' | '*' | '_';

// Compiled once rather than on every marker: an answer about globs or
// pointers has hundreds of them in a paragraph. None is global, so a nested
// call reusing one inside a match leaves no lastIndex behind.
const DEL = /^~~(?=\S)([\s\S]*?\S)~~/;
const STRONG = {
  '*': /^\*\*(?=\S)([\s\S]*?\S)\*\*/,
  _: /^__(?=\S)([\s\S]*?\S)__/,
};
const EM = {
  '*': /^\*(?=\S)([\s\S]*?\S)\*(?!\*)/,
  _: /^_(?=\S)([\s\S]*?\S)_(?!_)/,
};

export function parseInline(text: string): Inline[] {
  const source = String(text ?? '');
  const nodes: Inline[] = [];
  let buffer = '';
  let index = 0;
  // Built on the first backtick, so a paragraph without code pays nothing.
  let mathScanEnd = 0;
  let dollarScanEnd = 0;
  let findCode: ((at: number) => CodeSpan | null) | null = null;
  // Markers known to have no closing anywhere after the current position. A
  // closing is judged by its own position alone, so a later opener's possible
  // closings are a subset of an earlier one's: once an opener has scanned to
  // the end and found none, every later opener of that kind would too, and
  // each would scan to the end again — quadratic in a paragraph of unclosed
  // `*`. Set only when the scan itself failed, not when the opener was
  // refused at its first character, which says nothing about what follows.
  const unclosed: Partial<Record<Marker, true>> = {};
  const noteUnclosed = (marker: Marker, width: number) => {
    if (!/\s/.test(source[index + width] ?? '')) unclosed[marker] = true;
  };

  const flush = () => {
    if (buffer) {
      nodes.push({ type: 'text', value: buffer });
      buffer = '';
    }
  };
  const push = (node: Inline) => {
    flush();
    nodes.push(node);
  };

  while (index < source.length) {
    const char = source[index]!;
    const rest = source.slice(index);

    if (rest.startsWith('\\(') && index >= mathScanEnd) {
      let close = index + 2;
      while (close < source.length) {
        if (source[close] !== '\\') { close++; continue; }
        const next = source[close + 1];
        if (next === ')' && close > index + 2) break;
        if (!next || /[\n\r\u2028\u2029]/.test(next)) break;
        close += 2;
      }
      if (source[close + 1] === ')') {
        push({ type: 'math', value: source.slice(index + 2, close).trim(), display: false });
        index = close + 2;
        continue;
      }
      // Later openers in this prefix would scan up to the same line break or end.
      mathScanEnd = close + 1;
    }

    // A backslash at the very end of a block has nothing after it to escape.
    // An undefined next character must not reach ESCAPABLE.includes, which is
    // true for the empty string, or the branch appends `undefined` to the text.
    const escaped = source[index + 1];
    if (char === '\\' && escaped !== undefined && ESCAPABLE.includes(escaped)) {
      buffer += escaped;
      index += 2;
      continue;
    }

    if (char === '\n') {
      push({ type: 'br' });
      index += 1;
      continue;
    }

    if (char === '`') {
      // The longest run of backticks opens the span, so `` ` `` works.
      findCode ??= codeSpanFinder(source);
      const span = findCode(index);
      if (span) {
        push({ type: 'codespan', value: span.value });
        index = span.end;
        continue;
      }
    }

    if (char === '[' || (char === '!' && source[index + 1] === '[')) {
      const link = matchLink(rest);
      if (link) {
        push(link.node);
        index += link.length;
        continue;
      }
    }

    if (char === '<') {
      const auto = /^<((?:https?:\/\/|mailto:)[^>\s]+)>/i.exec(rest);
      if (auto) {
        const href = auto[1]!;
        push({ type: 'link', href, children: [{ type: 'text', value: href }] });
        index += auto[0].length;
        continue;
      }
    }

    if (char === '~' && source[index + 1] === '~' && !unclosed['~~']) {
      const del = DEL.exec(rest);
      if (del) {
        push({ type: 'del', children: parseInline(del[1] ?? '') });
        index += del[0].length;
        continue;
      }
      noteUnclosed('~~', 2);
    }

    // An underscore inside a word is snake_case, not emphasis — the single
    // most common false positive when a model talks about code or CSS.
    if ((char === '*' || char === '_') && !(char === '_' && isWordChar(source[index - 1]))) {
      if (char === '*' && rest.startsWith('***')) {
        const boldEm = /^\*\*\*(?=\S)([\s\S]*?\S)\*\*\*/.exec(rest);
        if (boldEm) {
          push({ type: 'strong', children: [{ type: 'em', children: parseInline(boldEm[1] ?? '') }] });
          index += boldEm[0].length;
          continue;
        }
      }
      const double = char === '*' ? '**' : '__';
      if (!unclosed[double]) {
        const strong = STRONG[char].exec(rest);
        if (strong) {
          push({ type: 'strong', children: parseInline(strong[1] ?? '') });
          index += strong[0].length;
          continue;
        }
        if (source[index + 1] === char) noteUnclosed(double, 2);
      }
      if (!unclosed[char]) {
        const em = EM[char].exec(rest);
        if (em && !(char === '_' && isWordChar(source[index + em[0].length]))) {
          push({ type: 'em', children: parseInline(em[1] ?? '') });
          index += em[0].length;
          continue;
        }
        if (!em) noteUnclosed(char, 1);
      }
    }

    if (rest.startsWith('$$')) {
      const mathBlock = /^\$\$((?:[^\\]|\\.)+?)\$\$/.exec(rest);
      if (mathBlock) {
        push({ type: 'math', value: mathBlock[1]!.trim(), display: true });
        index += mathBlock[0].length;
        continue;
      }
    }

    if (char === '$' && index >= dollarScanEnd) {
      const mathInline = /^\$((?!\s)(?:[^\$\\\n]|\\.)*?(?<!\s))\$(?!\d)/.exec(rest);
      if (mathInline && mathInline[1]) {
        const body = mathInline[1];
        // Avoid treating currency spans like "$500 and $600" as inline math:
        // a leading digit followed by words without math operators is prose.
        const looksCurrency = /^\d[\d,.]*\s+[a-zA-Z]/.test(body) && !/[=+\-*/^_\\<>]/.test(body);
        if (!looksCurrency) {
          push({ type: 'math', value: body, display: false });
          index += mathInline[0].length;
          continue;
        }
      } else if (!mathInline) {
        const nl = source.indexOf('\n', index + 1);
        dollarScanEnd = nl === -1 ? source.length : nl;
      }
    }

    buffer += char;
    index += 1;
  }

  flush();
  return nodes;
}

// --- blocks -------------------------------------------------------------------

// An ATX heading: up to three spaces, one to six hashes, a space or tab, then
// the text. Closing hashes, and the spaces around them, are not part of it.
//
// Scanned by hand rather than matched with
//   /^ {0,3}(#{1,6})[ \t]+(.*?)[ \t]*#*[ \t]*$/
// because that pattern backtracks about cubically on a long run of spaces
// inside the line: the lazy text group, the spaces after it and the closing
// hashes can each take the same run in many ways before the line is refused.
// Feedback and model output both reach this parser unbounded.
function atxHeading(line: string): { level: number; text: string } | null {
  // The pattern's `.` never matched a line or paragraph separator, so a line
  // carrying one was never a heading.
  if (/[\n\r\u2028\u2029]/.test(line)) return null;

  let start = 0;
  while (start < 3 && line[start] === ' ') start += 1;
  let end = start;
  while (line[end] === '#') end += 1;
  const level = end - start;
  if (level < 1 || level > 6 || (line[end] !== ' ' && line[end] !== '\t')) return null;

  let textStart = end;
  while (line[textStart] === ' ' || line[textStart] === '\t') textStart += 1;

  // The closing sequence is spaces, then one run of hashes, then spaces, and
  // it runs to the end of the line. Scanning back from the end finds where it
  // starts. Once the hashes have been passed, another hash beyond a gap of
  // spaces cannot belong to the sequence, so the text stops there.
  let cut = line.length;
  let phase = 0; // 0: trailing spaces, 1: in the hashes, 2: spaces before them
  for (let i = line.length - 1; i >= textStart; i -= 1) {
    const char = line[i];
    if (char === ' ' || char === '\t') {
      if (phase === 1) phase = 2;
    } else if (char === '#') {
      if (phase === 2) break;
      phase = 1;
    } else {
      break;
    }
    cut = i;
  }
  return { level, text: line.slice(textStart, cut) };
}

function splitRow(line: string): string[] {
  return line
    .trim()
    .replace(/^\|/, '')
    .replace(/\|$/, '')
    .split(/(?<!\\)\|/)
    .map((cell) => cell.trim().replace(/\\\|/g, '|'));
}

function columnAlign(cell: string): string {
  const start = cell.startsWith(':');
  const end = cell.endsWith(':');
  if (start && end) return 'center';
  if (end) return 'right';
  if (start) return 'left';
  return '';
}

export function parse(text: string): Block[] {
  return parseBlocks(text, 0);
}

// A quote or a list item holds whole blocks, so the parser recurses once per
// level of nesting. Past this depth the rest of the run is kept as paragraph
// text: an unbounded run of '>' overflowed the call stack, and renderInto had
// already emptied the element, so the whole message rendered blank.
const MAX_NESTING = 16;

function nested(body: string, depth: number): Block[] {
  if (depth >= MAX_NESTING) return [{ type: 'paragraph', children: parseInline(body) }];
  return parseBlocks(body, depth + 1);
}

/**
 * The lines after an opening fence up to its closing one, and the index past
 * it. An unclosed fence runs to the end of the input, as a code block that is
 * still being streamed does.
 */
function collectUntil(lines: string[], index: number, closing: RegExp): { body: string[]; next: number } {
  const body: string[] = [];
  while (index < lines.length && !closing.test(lines[index]!)) {
    body.push(lines[index]!);
    index += 1;
  }
  return { body, next: index + 1 };
}

/**
 * Whether a line opens a block of its own, and so ends the paragraph above it.
 * Kept beside the dispatch in parseBlocks: a block type added there and not
 * here is swallowed by any paragraph it follows.
 *
 * A table is not here. Whether a line starts one depends on the line after
 * it, and a paragraph whose text happens to contain pipes keeps them.
 */
function startsBlock(line: string): boolean {
  return FENCE_RE.test(line) ||
    MATH_SINGLE_RE.test(line) ||
    MATH_BLOCK_FENCE.test(line) ||
    HR_RE.test(line) ||
    !!atxHeading(line) ||
    QUOTE_RE.test(line) ||
    ITEM_RE.test(line);
}

function parseBlocks(text: string, depth: number): Block[] {
  const lines = String(text ?? '').replace(/\r\n?/g, '\n').split('\n');
  const blocks: Block[] = [];
  let index = 0;

  while (index < lines.length) {
    const line = lines[index]!;

    if (!line.trim()) {
      index += 1;
      continue;
    }

    const fence = FENCE_RE.exec(line);
    if (fence) {
      const marker = fence[1]![0] === '`' ? '`' : '~';
      const closing = new RegExp(`^ {0,3}${marker}{${fence[1]!.length},}[ \\t]*$`);
      const { body, next } = collectUntil(lines, index + 1, closing);
      index = next;
      blocks.push({ type: 'code', lang: fence[2] ?? '', text: body.join('\n') });
      continue;
    }

    const mathSingle = MATH_SINGLE_RE.exec(line);
    if (mathSingle) {
      const content = (mathSingle[1] ?? mathSingle[2] ?? '').trim();
      blocks.push({ type: 'math', text: content });
      index += 1;
      continue;
    }

    if (MATH_BLOCK_FENCE.test(line)) {
      const { body, next } = collectUntil(lines, index + 1, MATH_BLOCK_CLOSE);
      index = next;
      blocks.push({ type: 'math', text: body.join('\n') });
      continue;
    }

    if (HR_RE.test(line)) {
      blocks.push({ type: 'hr' });
      index += 1;
      continue;
    }

    const heading = atxHeading(line);
    if (heading) {
      blocks.push({ type: 'heading', level: heading.level, children: parseInline(heading.text) });
      index += 1;
      continue;
    }

    if (QUOTE_RE.test(line)) {
      const body: string[] = [];
      while (index < lines.length && (QUOTE_RE.test(lines[index]!) || (body.length > 0 && lines[index]!.trim()))) {
        const quoted = QUOTE_RE.exec(lines[index]!);
        body.push(quoted ? quoted[1]! : lines[index]!);
        index += 1;
      }
      blocks.push({ type: 'blockquote', children: nested(body.join('\n'), depth) });
      continue;
    }

    // A table needs its delimiter row to be the very next line; without it
    // the pipes are just pipes in a paragraph.
    const next = lines[index + 1];
    if (line.includes('|') && next !== undefined && TABLE_DIVIDER_RE.test(next) && next.includes('-')) {
      const header = splitRow(line);
      const align = splitRow(next).map(columnAlign);
      index += 2;
      const rows: string[][] = [];
      while (index < lines.length && lines[index]!.trim() && lines[index]!.includes('|')) {
        rows.push(splitRow(lines[index]!));
        index += 1;
      }
      blocks.push({
        type: 'table',
        align,
        header: header.map(parseInline),
        rows: rows.map((row) => row.map(parseInline)),
      });
      continue;
    }

    const item = ITEM_RE.exec(line);
    if (item) {
      const ordered = /\d/.test(item[2]!);
      const start = ordered ? parseInt(item[2]!, 10) : 1;
      const baseIndent = item[1]!.length;
      const items: Block[][] = [];

      while (index < lines.length) {
        const entry = ITEM_RE.exec(lines[index]!);
        if (!entry || entry[1]!.length > baseIndent + 1 || /\d/.test(entry[2]!) !== ordered) break;

        const body = [entry[3] ?? ''];
        index += 1;
        // Continuation lines: the item's own wrapped text, plus anything
        // indented under its marker — which is how a nested list stays nested
        // instead of flattening into its parent. Narrower than startsBlock on
        // purpose: a heading, quote or rule written under an item belongs to
        // it, and nested() parses it inside the item rather than ending the list.
        while (index < lines.length && lines[index]!.trim() && !FENCE_RE.test(lines[index]!)) {
          const sibling = ITEM_RE.exec(lines[index]!);
          if (sibling && sibling[1]!.length <= baseIndent + 1) break;
          body.push(lines[index]!.replace(/^ {1,4}/, ''));
          index += 1;
        }
        items.push(nested(body.join('\n'), depth));
      }
      blocks.push({ type: 'list', ordered, start, items });
      continue;
    }

    const paragraph: string[] = [];
    while (index < lines.length && lines[index]!.trim() && !startsBlock(lines[index]!)) {
      paragraph.push(lines[index]!.trim());
      index += 1;
    }
    blocks.push({ type: 'paragraph', children: parseInline(paragraph.join('\n')) });
  }

  return blocks;
}

// --- rendering ------------------------------------------------------------------

function renderInline(nodes: Inline[], parent: Node): void {
  for (const node of nodes) {
    switch (node.type) {
      case 'text':
        parent.appendChild(document.createTextNode(node.value));
        break;
      case 'br':
        parent.appendChild(document.createElement('br'));
        break;
      case 'codespan': {
        const code = document.createElement('code');
        code.textContent = node.value;
        parent.appendChild(code);
        break;
      }
      case 'math': {
        const renderer = mathRenderer();
        parent.appendChild(renderer
          ? renderer.renderMath(node.value, node.display)
          : mathSource(node.value, node.display));
        break;
      }
      case 'link': {
        const link = document.createElement('a');
        link.href = node.href;
        link.target = '_blank';
        link.rel = 'noopener noreferrer';
        renderInline(node.children, link);
        parent.appendChild(link);
        break;
      }
      default: {
        const element = document.createElement(node.type === 'span' ? 'span' : node.type);
        renderInline(node.children, element);
        parent.appendChild(element);
      }
    }
  }
}

// Long enough for the word to be read, short enough that a reader copying two
// blocks in a row is not left wondering which one the label belongs to.
const COPIED_SHOWN_MS = 1500;

/** A round icon button for the header above a code block. */
function codeControl(icon: OaIcon, label: string, onClick: () => void): HTMLButtonElement {
  const control = document.createElement('button');
  control.type = 'button';
  control.className = 'ai-code-btn';
  control.title = label;
  control.setAttribute('aria-label', label);
  control.appendChild(iconElement(icon, 15));
  control.addEventListener('click', onClick);
  return control;
}

function copyControl(text: string): HTMLButtonElement {
  // renderInto rebuilds the transcript on every streamed delta, so this button
  // is thrown away and made again constantly. Everything it owns — the
  // listener and the revert timer — is held on the element itself; nothing is
  // registered on document, and a detached button's pending timer only ever
  // writes to the node that is already gone.
  let revert = 0;
  const control = codeControl(IconCopy, t('copy'), () => {
    void copyToClipboard(text).then((copied) => {
      if (!copied) return;
      // The glyph is the whole message now that the control is an icon: a
      // tick where the two sheets were says it landed without the header
      // changing width mid-read.
      control.replaceChildren(iconElement(IconCheck, 15));
      control.classList.add('copied');
      control.title = t('copied');
      window.clearTimeout(revert);
      revert = window.setTimeout(() => {
        control.replaceChildren(iconElement(IconCopy, 15));
        control.classList.remove('copied');
        control.title = t('copy');
      }, COPIED_SHOWN_MS);
    });
  });
  return control;
}

/**
 * Hands the reader the block as a file, built in their own browser.
 *
 * A blob and an object URL rather than a round trip: the text is already on
 * screen, so asking the server to send it back would be a request that can
 * only fail. The URL is released on the next task — revoking it in the same
 * one races the download the click just started.
 */
function saveText(name: string, text: string): void {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }));
  const link = document.createElement('a');
  link.href = url;
  link.download = name;
  // Attached because a link that is not in the document does not reliably
  // receive a synthetic click in every engine.
  document.body.appendChild(link);
  link.click();
  link.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 0);
}

/**
 * The bar over a fenced block: what it is written in, and the two things a
 * reader wants to do with it.
 *
 * The language is the fence's own tag when the model wrote one and a guess
 * from the source when it did not, which is most of the time — see
 * `chat/code.ts`.
 */
function codeHead(language: CodeLanguage, text: string): HTMLDivElement {
  const head = document.createElement('div');
  head.className = 'ai-code-head';

  const name = document.createElement('span');
  name.className = 'ai-code-lang';
  name.textContent = language.label;
  head.appendChild(name);

  const actions = document.createElement('span');
  actions.className = 'ai-code-actions';
  actions.appendChild(codeControl(IconDownload, t('download'), () => {
    saveText(`snippet.${language.extension}`, text);
  }));
  actions.appendChild(copyControl(text));
  head.appendChild(actions);
  return head;
}

function renderBlock(block: Block): Node {
  switch (block.type) {
    case 'hr':
      return document.createElement('hr');

    case 'math': {
      const renderer = mathRenderer();
      return renderer ? renderer.renderMath(block.text, true) : mathSource(block.text, true);
    }

    case 'heading': {
      const level = Math.min(6, Math.max(1, block.level));
      const heading = document.createElement(`h${level}`);
      renderInline(block.children, heading);
      return heading;
    }

    case 'code': {
      const pre = document.createElement('pre');
      const code = document.createElement('code');
      code.textContent = block.text;
      const tag = SAFE_LANG_RE.test(block.lang) ? block.lang.toLowerCase() : '';
      const language = describeCode(tag, block.text);
      // The class still carries the fence's own tag rather than a guess: it is
      // what a highlighter would key off, and naming a language the author
      // never claimed is a stronger statement than a label on a header.
      if (tag) code.className = `language-${tag}`;
      pre.appendChild(code);

      // The wrapper holds the header as well as the <pre>: the <pre> scrolls
      // horizontally, and controls inside it would slide away with the long
      // line the reader scrolled to see.
      const wrap = document.createElement('div');
      wrap.className = 'ai-code';
      wrap.appendChild(codeHead(language, block.text));
      wrap.appendChild(pre);
      return wrap;
    }

    case 'blockquote': {
      const quote = document.createElement('blockquote');
      for (const child of block.children) quote.appendChild(renderBlock(child));
      return quote;
    }

    case 'list': {
      const list = document.createElement(block.ordered ? 'ol' : 'ul');
      if (block.ordered && block.start !== 1) (list as HTMLOListElement).start = block.start;
      for (const item of block.items) {
        const li = document.createElement('li');
        item.forEach((child, position) => {
          // A one-paragraph item renders inline, which is what keeps a short
          // bullet list tight instead of double-spaced.
          if (position === 0 && child.type === 'paragraph' && item.length === 1) {
            renderInline(child.children, li);
            return;
          }
          li.appendChild(renderBlock(child));
        });
        list.appendChild(li);
      }
      return list;
    }

    case 'table': {
      const table = document.createElement('table');
      const thead = document.createElement('thead');
      const headRow = document.createElement('tr');
      block.header.forEach((cell, column) => headRow.appendChild(renderCell('th', cell, block.align[column])));
      thead.appendChild(headRow);
      table.appendChild(thead);

      const tbody = document.createElement('tbody');
      for (const row of block.rows) {
        const tr = document.createElement('tr');
        row.forEach((cell, column) => tr.appendChild(renderCell('td', cell, block.align[column])));
        tbody.appendChild(tr);
      }
      table.appendChild(tbody);
      return table;
    }

    default: {
      const paragraph = document.createElement('p');
      renderInline(block.children, paragraph);
      return paragraph;
    }
  }
}

function renderCell(tag: 'th' | 'td', cell: Inline[], align: string | undefined): HTMLTableCellElement {
  const element = document.createElement(tag);
  if (align) element.style.textAlign = align;
  renderInline(cell, element);
  return element;
}

export function render(text: string): DocumentFragment {
  const fragment = document.createDocumentFragment();
  for (const block of parse(text)) fragment.appendChild(renderBlock(block));
  return fragment;
}

// Replaces an element's contents. textContent = '' rather than innerHTML = ''
// for the same reason the renderer avoids innerHTML everywhere else.
export function renderInto(element: Element, text: string): Element {
  element.textContent = '';
  drewPlaceholder = false;
  element.appendChild(render(text));
  // Only while the renderer is still in flight. Once it is here nothing draws
  // a placeholder again, so the map empties and stays empty.
  if (drewPlaceholder) awaitingMath.set(element, text);
  else awaitingMath.delete(element);
  return element;
}

// Read by the tests: once a load attempt has settled, nothing should still be
// held waiting for it.
export function pendingMathCount(): number {
  return awaitingMath.size;
}
