# Obsidian Arc — Server Architecture

The plan for turning the current standalone, bring-your-own-key chat surface
into a self-hosted, multi-user AI chat server, without losing the product it
already is.

The governing constraint is stated once here and applies to every decision
below: **this is a small program**. A single Go binary with an embedded
frontend, one database, no sidecars, no Python, no broker, no cache tier. If
two designs do the same job, the one with fewer moving parts wins.

---

## 1. What is here today

This section describes the standalone build the plan started from, as it was
then. Its stylesheets and scripts have since become `web/src/styles/_chat.scss`,
`_workspace.scss` and the Vue components; the table keeps the original names
because it records where the port began.

| | |
| --- | --- |
| Frontend | Vanilla JavaScript, no framework, no bundler, no build step |
| Module system | 8 UMD-style scripts attached to `globalThis`, loaded by `<script>` tags |
| Styling | 2 hand-written stylesheets driven by `--ai-*` CSS custom properties |
| State | In-memory closures; persistence to `localStorage` through a `chrome.storage.local`-shaped adapter |
| Networking | The browser calls Anthropic / OpenAI-compatible endpoints directly, with the user's own key |
| Dev server | `python -m http.server` |
| Dependencies | None. Zero runtime deps, zero dev deps |
| Tests / lint / types | None |

| File | Lines | Role |
| --- | --- | --- |
| `src/chat.js` | 1013 | The chat surface: rail, transcript, composer, streaming, editing, attachments |
| `src/provider.js` | 804 | Anthropic + OpenAI-compatible clients, SSE parsing, config, key encryption |
| `src/workspace.js` | 796 | Header bar (model chip, theme, settings) + settings drawer |
| `src/markdown.js` | 435 | XSS-safe Markdown renderer that never touches `innerHTML` |
| `src/store.js` | 255 | Conversation model, normalization, caps |
| `src/color-utils.js` | 140 | Accent-color light/dark contrast math |
| `src/adapters.js` | 94 | `localStorage` storage shim |
| `src/image.js` | 76 | Client-side image downscale before attachment |
| `src/chat.css` | 1160 | Design tokens + the entire chat visual language |
| `src/workspace.css` | 534 | Header, chip menu, drawer, form controls, color picker |

### The important structural fact

`chat.js` already has exactly the seam this migration needs. It knows nothing
about providers. Its host hands it two functions:

```js
getStatus()  // -> { configured, vision, streaming }
send({ turns, signal, onReply, onThinking })  // -> { reply, thinking, stats, ... }
```

`workspace.js` is the reference host that implements those against
`provider.js`. Swapping "the browser calls Anthropic with the user's key" for
"the browser calls our server, which calls Anthropic with the admin's key" is
a **replacement of that host**, not a rewrite of the chat. The design language
survives because the file that draws it is barely touched.

---

## 2. UI architecture worth naming

These are the things that make the product feel the way it does. Every one of
them is preserved.

- **Layout** — a rounded 18px container per surface; a 260px conversation rail
  that slides out by negative margin (contents never reflow mid-animation);
  a single 680px reading column centred in the transcript.
- **Message shape** — the user's words in a violet bubble with an asymmetric
  `16px 16px 4px 16px` radius; the assistant's set as plain prose on the page,
  so a long answer reads as a document rather than a chat log.
- **Reasoning** — a quiet `<details>` with a left rule, auto-scrolled while
  live, collapsed once done.
- **Stats line** — the quietest thing in the message: duration, streamed /
  one-shot, first-token latency, token counts, tok/s.
- **Composer** — a 26px pill on `--ai-surface-container-high`, attach button
  on the left, send/stop morphing on the right, focus ring on the whole pill.
- **Model selector** — a header chip that opens a menu of `title` + `sub`
  rows, with a "manage models" footer that jumps to settings.
- **Settings** — a right-side drawer, 420px, sections separated by uppercase
  subheads, with an accent picker of 10 dots plus a custom hex row.
- **Motion** — `oaRise` on conversation change, a caret that blinks at the live end of a streaming answer, a
  0.34s `--ai-ease-standard` (`cubic-bezier(0.2, 0, 0, 1)`) rail slide, and a full
  `prefers-reduced-motion` path that turns all of it off.
- **Theme** — light values on `:root`, dark by `prefers-color-scheme`, forced
  by `[data-theme]`; one accent hue clamped per scheme by `color-utils.js` so
  a single pick stays readable on both white and near-black, and tinted into
  `--ai-state-hover` so the whole interface reads as being *in* that color.

---

## 3. Keep / refactor / rewrite

### Keep, essentially verbatim

| What | Why |
| --- | --- |
| `chat.css`, `workspace.css` | This *is* the design language. Ported to the new build unchanged except for new selectors. |
| `markdown.js` | Genuinely good: token tree + `createElement`, no `innerHTML` path, images downgraded to links, `javascript:` links rendered as text. Retype as TS, keep the logic. |
| `color-utils.js` | Small, correct, and the reason one hue works in both schemes. |
| `image.js` | Client-side downscale is still wanted — it now saves upload bandwidth and server storage instead of `localStorage` quota. |
| `chat.js` render + interaction code | Transcript rendering, editing, regenerate, streaming fast-path, drag/drop, attachments strip, empty state, suggestion chips. |
| `workspace.js` header + drawer chrome | Chip menu, drawer open/close, field/checkbox helpers, accent grid. |

### Refactor

| What | Into what |
| --- | --- |
| `store.js` persistence | Same in-memory conversation shape, but backed by the server API instead of `localStorage`. The normalization caps move server-side, where they belong. |
| `chat.js` state | Still a closure, but with the storage/`persist()` calls replaced by an injected `ConversationStore` port. Its ~15 mutable locals stay — a full re-render of a 680px column is cheap and the `updatePending()` fast-path already handles the streaming case. |
| `provider.js` | Split. The *logic* (message building, adjacent-role merging, `<think>` splitting, SSE framing, usage extraction, error explanation) is ported to Go as the provider adapters. The *browser-side* remnant is a thin SSE client against our own API. |
| `workspace.js` settings drawer | Sections re-scoped: API key / base URL / provider move to Admin; profile, default model, default reasoning, wallpaper move in. |
| `adapters.js` | Shrinks to a preferences shim (theme, accent, wallpaper) — chat history no longer lives in `localStorage`. |
| Global `<script>` + `globalThis` modules | ES modules + TypeScript, bundled by Vite, embedded into the Go binary. |

### Delete

- The direct-to-provider network path and everything that supports it:
  `anthropic-dangerous-direct-browser-access`, the AES-GCM key-at-rest toggle,
  the "detect models" call from the browser (moves to Admin, server-side).
- `python -m http.server` as the dev server and `npm start`.
- The `localStorage` conversation store and its size caps.

---

## 4. Target architecture

```
                   ┌─────────────────────────────────────────┐
   browser ────────│ Go binary (single process)              │
                   │                                         │
   SPA  ───────────┤ embed.FS  →  static SPA + index fallback │
   fetch/SSE ──────┤ net/http  →  middleware → module handlers│
                   │                    │                    │
                   │              chat gateway                │
                   │            ┌───────┴────────┐            │
                   │        quota            adapter registry │
                   │            │             ┌────┴─────┐    │
                   │        usage ledger      openai  anthropic
                   │            │                 │      │    │
                   └────────────┼─────────────────┼──────┼────┘
                                │                 ▼      ▼
                          ┌─────┴──────┐      upstream providers
                          │ PostgreSQL │
                          │ or SQLite  │
                          └────────────┘
```

**Modular monolith.** One process, one binary, one database. Modules are Go
packages with an explicit surface, not services. A module owns its tables and
exposes a `Service` struct; other modules depend on the interface they need,
declared on the consumer side.

No Redis, no queue, no worker pool, no cron daemon. The only background
goroutines are: `http.Server`'s own, and a single janitor ticking every 10
minutes to expire sessions and drop stale quota buckets.

### Directory layout

```
cmd/server/main.go            flags/env → wire → serve → graceful shutdown
internal/
  config/      Config struct from env + flags, one source of truth
  database/    open(sqlite|postgres), dialect rebind, tx helper, migrations/*.sql (embedded)
  httpx/       ServeMux wiring, middleware, JSON + SSE helpers, typed errors
  auth/        argon2id, sessions, register/login/logout, RequireUser / RequireAdmin
  user/        user store + service, self-profile handlers
  group/       groups, model permissions, per-group quota policy
  provider/    provider CRUD, API-key encryption, upstream model listing
  model/       model CRUD, capabilities, credit weights, per-user visible list
  adapter/     unified ChatRequest/Event + openai.go + anthropic.go + registry
  chat/        the gateway: permission → quota → adapter → stream → persist → ledger
  conversation/ conversations, messages, attachments (all user-scoped)
  usage/       ledger writes + aggregation queries
  quota/       policy resolution (global→group→user), atomic counters, enforcement
  settings/    global key/value settings
  admin/       admin-only handlers over the modules above
  web/         embed.FS of the built frontend + SPA fallback
  plugin/      the plugin registry and the Host a plugin's Setup attaches to
plugins/       optional features, one package each, compiled in by build tag
web/           Vue 3 + SCSS frontend source, built by Vite
               (web/src/plugins/: each plugin's browser half, a chunk of its own)
```

Handlers live with their module. There is no `handlers/` dump and no
`repository/service/usecase/entity` ladder — a module is
`store.go` (SQL), `service.go` (rules), `http.go` (transport), `types.go`.

### Dependencies

Go, direct:

| Module | For | Why this one |
| --- | --- | --- |
| `modernc.org/sqlite` | SQLite driver | Pure Go: no cgo, static binary, trivial cross-compile. Behind a `nosqlite` build tag for Postgres-only builds. |
| `github.com/jackc/pgx/v5` | Postgres driver | The standard, and its `stdlib` shim keeps everything on `database/sql`. |
| `golang.org/x/crypto` | argon2id, the SSH console | Official. |
| `github.com/tetratelabs/wazero` | The plugin-package sandbox | Pure Go WebAssembly runtime, so the binary stays static; about 2.8 MB of it. |

That is the whole list. `golang.org/x/sync` is linked too, but only
indirectly, through pgx's pool; merging concurrent requests for one heavy
backoffice aggregation is `internal/flight`, a page with `singleflight`'s
behaviour, so it is not a fifth direct dependency. Routing is `net/http`'s `ServeMux` (Go 1.22 method +
wildcard patterns). Migrations are a 60-line runner over an `embed.FS`. No
ORM, no query builder, no logging framework (`log/slog` is in the standard
library), no config library.

Frontend, runtime:

| Package | For | Why this one |
| --- | --- | --- |
| `vue` | The interface | The screens are a graph of small components with a lot of shared state — a model picker the composer reads, an allowance the composer and the backoffice both draw. The hand-written version redrew whole screens on every change and had a hand-rolled fast path in the transcript to survive it; that fast path is the part that kept going subtly wrong, and it is gone. |
| `vue-router` | Routing | The five panel routes are children of the chat, which is exactly what nested routes are. The hand-written router could not express that and each of those screens re-created the chat behind it instead. |
| `@vueuse/core` | Composables | Listeners, observers and timers that are torn down with the component that made them. Most of the leaks the old code documented in comments are this package's default behaviour. |
| `lucide-vue-next` | Icons | The icon factory and default attributes; the glyphs themselves are still this project's own paths, so the port did not silently redraw forty icons. See `web/src/icons/index.ts`. |

Build: `vite`, `@vitejs/plugin-vue`, `typescript`, `vue-tsc`, `sass`. No
component library, no CSS framework, no state-management library: the
stylesheets are the same hand-written `--ai-*` tokens, and the two stores are
a handful of `ref`s in `stores/session.ts` and `chat/useChat.ts`.

### Performance targets, and what was measured

| | Target | Measured |
| --- | --- | --- |
| Idle resident memory (SQLite, no traffic) | < 30 MB | ~16 MB |
| Cold start to serving | < 100 ms | 28 ms |
| Binary (SQLite + embedded SPA) | < 30 MB | 29.35 MB (25.65 MB using `-tags nosqlite`, Linux amd64, Go 1.27.5), including 0.45 MB of precompressed frontend assets and 0.41 MB of embedded zone data. |
| Frontend, on the wire | < 135 kB | 174.97 kB with brotli (154.36 JS + 20.61 CSS), 207.62 kB with gzip. The enforced gzip budget is 210 kB. |
| Background goroutines at idle | 3 | 3 (request log, janitor, backup scheduler) |
| Under load, 200 streamed turns at 20 concurrent | — | ~54 MB peak, 11 OS threads |

Measured on 2026-11-18 after the audit fixes. The image lab loads 5.81 kB of gzip JavaScript when opened from chat or the backoffice. The build has 22 core assets. The Chinese dictionary is 21.16 kB gzip and 17.59 kB brotli. Backoffice Chinese adds 39.42 kB gzip. The backoffice itself adds 182.25 kB JS and 15.88 kB CSS gzip. All precompressed brotli copies total 425,727 bytes. Go 1.27.4 with `-trimpath -ldflags="-s -w"` produced 28,594,336 bytes for Linux amd64 and 24,891,552 bytes with `-tags nosqlite`.

Remeasured on 2026-11-14 after per-message web search joined the composer
and, from main, the image lab appends the picked aspect ratio, a generation
that finishes after the panel closes announces itself with a toast, and the
bell marks both feeds read as it opens. The search switch is on the first
screen: the wait it explains happens before the first token, so it is not a
later chunk. First paint is 209.16 kB with Go's gzip (184.95 JS + 24.21 CSS)
and 175.79 kB with brotli (155.20 JS + 20.58 CSS), past the previous 208 kB
budget, which is now 210 kB because 209.16 does not fit in 209. Chinese adds
21.10 kB gzip / 17.54 kB brotli; the backoffice's Chinese adds 39.06 kB gzip.
The backoffice adds 180.81 kB JS + 15.86 kB CSS gzip. Linux amd64, Go 1.27.3,
`-trimpath -ldflags="-s -w"`: 28,340,384 bytes (24,637,600 with `-tags nosqlite`);
the brotli copies total 421,422 bytes. There are still 21 core assets.

Remeasured on 2026-12-27 after updating the model square (/pricing), with per-model reachable groups for the group switcher, resolved tier brackets, progressive tier notes and the cache-1h column on its cards: the build has 24 core assets, PricingView adds 4.46 kB JS + 1.26 kB CSS gzip fetched only for that page, the Chinese dictionary is 21.89 kB gzip, the backoffice Chinese 40.36 kB gzip, and the backoffice 185.44 kB JS + 15.88 kB CSS gzip. First paint is 207.63 kB gzip and 175.08 kB brotli (154.47 JS + 20.61 CSS), within the unchanged 210 kB budget. All 26 precompressed brotli copies total 445,482 bytes. Go 1.27.5 with `-trimpath -ldflags="-s -w"` produced 29,348,103 bytes for Linux amd64 and 25,645,319 bytes with `-tags nosqlite`.

Remeasured on 2026-12-27 after stilling model square transitions under reduced motion and giving its copy buttons a 32px minimum height: the build has 24 core assets, PricingView adds 4.46 kB JS + 1.30 kB CSS gzip fetched only for that page, the Chinese dictionary is 21.89 kB gzip, the backoffice Chinese 40.36 kB gzip, and the backoffice 185.45 kB JS + 15.88 kB CSS gzip. First paint is 207.62 kB gzip and 175.02 kB brotli (154.41 JS + 20.61 CSS), within the unchanged 210 kB budget. All 26 precompressed brotli copies total 445,454 bytes. Go 1.27.5 with `-trimpath -ldflags="-s -w"` produced 29,348,103 bytes for Linux amd64 and 25,645,319 bytes with `-tags nosqlite`.

Remeasured on 2026-12-27 after separating model square badge hierarchy and framing unit prices as summary blocks: the build has 24 core assets, PricingView adds 4.50 kB JS + 1.33 kB CSS gzip fetched only for that page, the Chinese dictionary is 21.89 kB gzip, the backoffice Chinese 40.36 kB gzip, and the backoffice 185.44 kB JS + 15.88 kB CSS gzip. First paint is 207.62 kB gzip and 174.97 kB brotli (154.36 JS + 20.61 CSS), within the unchanged 210 kB budget. All 26 precompressed brotli copies total 445,328 bytes. Go 1.27.5 with `-trimpath -ldflags="-s -w"` produced 29,348,103 bytes for Linux amd64 and 25,645,319 bytes with `-tags nosqlite`.

Remeasured on 2026-11-08 after adding optional API request-body recording: 28,324,000 bytes Linux amd64 (24,625,312 without SQLite), first paint 207.96 kB gzip / 174.88 kB brotli. Recording is off by default, capped at 256 KiB per request and loaded separately from log listings.

Remeasured on 2026-11-08 after moving model information from the picker footer
into a detail face inside the existing picker and centering its copy icon alongside the API name. The list height is retained during a continuous two-face slide; the animated
shell owns its rounded surface and shadow. The empty-conversation subtitle
was removed. Its script and stylesheet load only after an information
click: 1.24 kB JS + 0.55 kB CSS gzip, 1.13 kB JS + 0.43 kB CSS brotli.
The build now has 21 core assets. First paint is 207.96 kB gzip
(183.79 JS + 24.17 CSS) and 174.88 kB brotli (154.27 JS + 20.54 CSS), within
the unchanged 208 kB budget. Chinese adds 20.94 kB gzip / 17.41 kB brotli.
Linux amd64, Go 1.27.3, `-trimpath -ldflags="-s -w"`: 28,324,000 bytes
(24,625,312 with `-tags nosqlite`).

Remeasured on 2026-11-08 after placing chat notices on the chat surface: first paint is 207.83 kB gzip (183.62 JS + 24.20 CSS) and 174.82 kB brotli (154.22 JS + 20.60 CSS).

Remeasured on 2026-11-06 after the transcript stopped anchoring while a side panel slides: first paint is 207.76 kB gzip (183.60 JS + 24.16 CSS) and 174.57 kB brotli (153.94 JS + 20.62 CSS).

Remeasured on 2026-11-05 after the session and notification fixes: first paint is 207.75 kB gzip and 174.49 kB brotli.

Remeasured on 2026-11-04 after registration gained user agreement and privacy
policy controls. The provider sign-up completion form is now fetched only when
needed, keeping the unchanged 208 kB first-paint budget: 207.41 kB with Go's
gzip (183.26 JS + 24.15 CSS), 174.18 kB with brotli (153.63 JS + 20.54 CSS).
There are 19 core assets. The completion form adds 2.49 kB gzip / 2.20 kB
brotli when opened. The backoffice adds 179.58 kB JS + 15.87 kB CSS gzip;
Chinese adds 20.95 kB and the backoffice dictionary 38.99 kB. Linux amd64,
Go 1.27.3, `-trimpath -ldflags="-s -w"`: 28,147,872 bytes (24,445,088
with `-tags nosqlite`); brotli copies total 417,045 bytes.

Remeasured on 2026-10-31, after the model picker's detail sheet gained the
API-facing model name. Its label shares the core dictionary with the model
editor; the public catalogue uses the same naming rules as the compatible
API. First paint is 207.94 kB with Go's gzip (183.85 JS + 24.09 CSS),
174.64 kB with brotli (154.12 JS + 20.52 CSS), within the unchanged 208 kB
budget and 18 core assets. The backoffice adds 179.00 kB JS + 15.87 kB CSS
with gzip; Chinese adds 20.84 kB plus 38.49 kB for the backoffice. Built as
below, the Linux amd64 binary is 28,135,584 bytes (24,432,800 without
SQLite), and the brotli copies total 414,707 bytes.

Remeasured on 2026-10-31, after checkbox ticks changed to a single joined
stroke and the bulk-action bar gained entry and exit transitions. First paint
is 207.91 kB with Go's gzip (183.81 JS + 24.09 CSS), 174.55 kB with brotli
(154.03 JS + 20.52 CSS), within the unchanged 208 kB budget. The backoffice
adds 179.01 kB JS + 15.87 kB CSS with gzip. All 18 core assets remain; the
Linux amd64 binary, built as below, is still 28,131,488 bytes (24,428,704
without SQLite), and the brotli copies total 414,505 bytes.

Remeasured on 2026-10-29, after Rune was added below the backoffice overview.
Its conversation, work-mode controls and geometric ASCII field stay in the
existing backoffice chunk; all 18 core assets and the 208 kB build budget
remain unchanged. The ordinary chat field now reads its geometry on resize
instead of on every animation frame. Menu containment and select following
use small native listeners and frame handles; the proof-of-work search is
serialized once for both execution paths, so the bundler minifies both.
Backoffice frame styles travel with the backoffice. First paint is 207.77 kB with Go's gzip
(183.82 JS + 23.95 CSS), 174.46 kB with brotli (154.22 JS + 20.37 CSS).
The backoffice adds 178.99 kB JS + 15.79 kB CSS with gzip; its Chinese adds
38.50 kB. Linux amd64, Go 1.27.3, `-trimpath -ldflags '-s -w'` produces
28,131,488 bytes (24,428,704 without SQLite); the brotli copies total
414,433 bytes. The wire figures, binaries and brotli total were remeasured on
2026-10-30 after left and right sign-in panels and the login/registration
expansion animation were added. The original floating-card layouts remain
available; the animation and background previews add no chunks. Both build
gates measure the server's own gzip response, with the same 208 kB limit:
Node's codec can vary across versions and CPUs and is not the response sent
to a browser. These figures describe the preceding build.

The current figures were refreshed on 2026-10-30 after registration UA
visibility controls and Gravatar / WeAvatar support were added. Custom avatars
retain priority; the configured email avatar services are tried in order for
empty avatars, with the second requested only if the first has no image or fails.

Remeasured on 2026-10-31 after page slides retained their outgoing route
and shared their duration with Vue. First paint is 207.77 kB with gzip and
174.46 kB with brotli; the binaries remain the same size and the brotli
copies total 414,433 bytes. The 18 core assets and 208 kB budget are unchanged.

Rune uses a permission-filtered console catalogue and the existing command
transport, so every operation reaches the same backoffice authorization,
verification and audit checks as a manual operation. The default mode asks
before every command; assisted mode automatically approves only commands
whose declared endpoints are all GETs; full access also runs writes within
the signed-in administrator's grants. A verification refusal pauses the
operation for the administrator to complete it and explicitly retry. Model
calls reserve and settle the ordinary chat allowance, including tool
continuations and interrupted calls. Management transcripts are held only
in this browser session and are cleared on reload or sign-out; the server
keeps the existing usage and administrative audit records.

Remeasured on 2026-10-29, after the history and folders became one rail
with drag and menu filing, and the header and account menu were regrouped.
The account menu's content and styles load on first open; the folder list's
content and styles load only for an account with folders or when starting
one. The triggers, loose rows and shared rename form remain on the entry.
The two deliberate splits keep the existing 208 kB build budget: the entry
is 207.60 kB with Go's gzip (183.84 JS + 23.76 CSS), 174.17 kB with brotli
(153.96 JS + 20.36 CSS). An account with folders also fetches 3.75 / 3.30 kB
(gzip / brotli); opening the account menu adds 2.52 / 2.15 kB. This is
18 core assets, each optional component owning its script and stylesheet.
The Linux amd64 binary, Go 1.27.3, `-trimpath -ldflags '-s -w'`, is
28,057,760 bytes (24,359,072 without SQLite); its brotli copies total about
0.41 MB. These figures describe the earlier rail build.

Remeasured on 2026-10-28 (UTC), after the empty conversation gained a field
of drifting characters behind it (with a switch for the instance and one
for each reader), the wait for a first token a dot-matrix pill, the model
list a search field, keyboard, tiles and an effort meter, and the rail a new
head and empty state:
206.66 kB with gzip (183.17 JS + 23.49 CSS) and 173.44 kB with brotli
(153.40 JS + 20.04 CSS), 5.25 and 4.33 kB more than below. Both are on the
first paint because the empty conversation is what the chat opens on, and
they took the bundle test's gzip budget from 204 kB to 208 kB, raised on
purpose and said so in the test. The vendors' model marks are a chunk of
their own, 6.51 kB gzipped, fetched the first time a model tile is drawn;
the other lazy chunks are unchanged.

Remeasured on 2026-10-19 (UTC), after the build stopped writing gzip copies.
Node's zlib picks its matching code by CPU: the same first paint gzipped at
level 9 came to 201.27 kB on an ARM Mac and 201.89 kB on CI's x86 runner, so
the figure the docs quote could not be reproduced by the test that holds them
to it. Brotli's encoder showed no such difference (169.74 kB in the latest
build), so the build keeps its brotli copies and gzip is left to
`httpx.Compress`, whose Go encoder at BestCompression gives the same bytes
everywhere. A browser that
takes only gzip receives 202.09 kB (179.23 JS + 22.86 CSS); one that takes
brotli still receives 169.74 kB. The lazy chunks, gzip then brotli: backoffice
171.30 / 137.49 kB plus 15.21 / 13.33 kB of stylesheet, Chinese dictionary
20.45 / 17.00 kB, the backoffice's Chinese 37.49 / 31.08 kB, terminal 8.06 /
7.35 kB plus 1.67 / 1.40 kB, math 3.76 / 3.26 kB, front page 4.17 / 3.68 kB
plus 3.89 / 3.40 kB, landing page 3.12 / 2.75 kB plus 0.62 / 0.51 kB. The
binary loses the gzip copies and is 28.01 MB (24.31 MB without SQLite), built
the same way as below. The bundle is unchanged. For the same reason the
bundle test no longer holds the docs to the build's own gzip column (Node's
zlib at its default level, 248.63 kB on the Mac against 249.16 kB on CI for
one build), which had kept CI red since 2026-10-15; it keeps its budget.

Remeasured on 2026-10-18 (UTC), after the review fixes below were merged
into one tree: the backoffice's refusals by code, the Options API branch
compiled out, the front page's and the landing page's stylesheets in their own
chunks, the backoffice's Chinese in its own, a conversation renamed in its row,
the build's brotli and gzip copies of every asset, and a provider sign-in that
carries a challenge started by a request rather than a form. To open the chat a
browser that takes brotli receives 169.11 kB (149.65 JS + 19.46 CSS) and one
that takes only gzip 201.27 kB (178.40 JS + 22.87 CSS); the build's gzip
column reads 201.97 kB (178.83 JS + 23.14 CSS), 2.03 kB under the bundle
test's 204 kB. The lazy chunks, gzip then brotli: backoffice 170.65 /
137.12 kB plus 15.25 / 13.33 kB of stylesheet, Chinese dictionary 20.06 /
16.92 kB, the backoffice's Chinese 36.94 / 30.87 kB, terminal 8.07 / 7.36 kB
plus 1.67 / 1.40 kB, math 3.73 / 3.25 kB, front page 4.15 / 3.68 kB plus
3.91 / 3.40 kB, landing page 3.12 / 2.75 kB plus 0.62 / 0.51 kB. The build
emits thirteen files besides the plugins'. The binary is 28.44 MB (24.74 MB
without SQLite), built the same way as below.

Remeasured on 2026-10-18 (UTC), after the zone database was compiled in
(`internal/checkin/tzdata.go`). A host with no zone files, Windows
among them, otherwise has `time.LoadLocation` fail, and the check-in and the
bonus pools would count their days in UTC. Nothing else moved, the frontend
included. The binary is 28.44 MB (24.74 MB without SQLite), up 0.41 MB from the
figure below, built the same way as below (`CGO_ENABLED=0 GOOS=linux
GOARCH=amd64`, `-trimpath`, `-ldflags "-s -w"`).

Remeasured on 2026-10-18 (UTC), after the build began compressing the
assets itself. Every file under `assets/` gets a brotli copy at quality 11 and
a gzip copy at level 9, in `dist/precompressed/`, and the server sends the one
the request accepts instead of compressing each uncached asset as it goes out;
brotli at that quality is far too slow to run per request. The first paint is
still counted as gzip, now the build's copy rather than Go's encoder: 205.67 kB
(179.16 JS + 26.52 CSS), down 0.02 kB. A browser that takes brotli receives
172.70 kB (150.47 JS + 22.23 CSS). The copies add 0.86 MB to the binary, which
is 28.03 MB (24.33 MB without SQLite), built the same way as below; the
originals stay, for the client that takes neither and for range requests.
Nothing else moved.

Remeasured on 2026-10-18 (UTC), after the second batch of left-over review
fixes. A provider sign-in that carries a challenge token or a proof now
leaves as a form post rather than a navigation, so neither lands in an
address; the helper that builds the form is on the sign-in page, in the
entry. 205.69 kB to open the chat (179.28 JS + 26.41 CSS), up 0.10 kB; the
build's estimate is 206.43 kB, 0.57 kB under the bundle test's 207 kB. The
backoffice's refusals now carry codes, and their sentences, in both
languages, travel with the backoffice and the Chinese dictionary rather than
the entry: backoffice 173.67 kB plus 15.24 kB of stylesheet, Chinese
dictionary 54.04 kB. The binary is 27.16 MB (23.49 MB without SQLite), built
the same way as below.

Remeasured on 2026-10-18 (UTC), after the review fixes: the Options API branch
of Vue is compiled out by both Vite configs, since nothing in the tree uses
it. 204.73 kB to open the chat (178.31 JS + 26.43 CSS), down 1.58 kB; the
build's estimate is 205.38 kB, 0.62 kB under the bundle test's 206 kB. The
lazy chunks are unchanged, and the binary still reads 27.10 MB (23.40 MB
without SQLite).

Remeasured on 2026-10-18 (UTC), after the account form's refusals were given
sentences of the page's own. A password change refused as unchanged or too
long, and a profile refused for its address, bio or avatar, read in the
reader's language instead of the server's English; the streaming caret takes
its blink phase from the page clock, so the last block being rebuilt on every
frame no longer holds it still; the account section of settings reads its
connections and authorizations the first time it is shown rather than when the
panel opens; and the five panels' full-screen switches are one component.
206.31 kB to open the chat (179.89 JS + 26.43 CSS), up 0.20 kB; the build's
estimate is 206.98 kB, 0.02 kB under the bundle test's 207 kB, which is why
the sign-in screen's split into smaller parts waits: each part measured as
more first paint, not less. The Chinese dictionary is 53.46 kB and the public
front page 4.17 kB; the other lazy chunks are unchanged.

Remeasured on 2026-10-18 (UTC), after a round of interface review fixes. A
refused request and a refused stream now read their error body through one
reader in `api/client.ts`, and a refused stream raises the backoffice's code
prompt as a refused request does; the two policy redirects in the router are
one ordered table; a report's kind, priority and status are named by
`lib/feedback.ts` for the reader's panel and the backoffice alike; and the
settings sections and the selects that offer translated choices work them
out once per change instead of on every render. 206.11 kB to open the chat
(179.70 JS + 26.41 CSS), up 0.29 kB; the build's estimate is 206.79 kB, 0.21
kB under the bundle test's 207 kB. The backoffice is 167.32 kB plus 15.24 kB
of stylesheet, the terminal 8.06 kB and the LaTeX renderer 3.76 kB, which
lost two aliases nothing called; the other lazy chunks are unchanged.

Remeasured on 2026-10-18 (UTC), after a round of chat review fixes. A
conversation is renamed in its row now rather than through the browser's
prompt, and both lists draw their rows with one shared component, so the
transcript's list no longer renders again on every streamed frame and
switching conversations redraws only the two rows that changed. Inline
emphasis remembers a marker that has no closing instead of scanning for one
again from every later opener. 205.82 kB to open the chat (179.41 JS + 26.41
CSS), up 0.16 kB; the build's estimate is 206.66 kB, 0.41 kB under the bundle
test's 207 kB. The backoffice is 167.26 kB plus 15.24 kB of stylesheet, the
public front page 4.13 kB and the terminal 8.04 kB; the other lazy chunks are
unchanged.

Remeasured on 2026-10-18 (UTC), after a second round of backoffice review
fixes. The accent and background-tint label tables the reader's appearance
settings and the site theme both show are one shared module now, and the
project list words a failed read the way the rest of the chat does. 205.66 kB
to open the chat (179.24 JS + 26.41 CSS), up 0.05 kB; the build's estimate is
206.38 kB, 0.62 kB under the bundle test's 207 kB. The audit trail's and the
shared pool's words moved from their own dictionaries into the backoffice's
English and the Chinese dictionary, so the backoffice is 167.30 kB plus 15.24
kB of stylesheet and the Chinese dictionary 53.40 kB; the other lazy chunks
are unchanged.

Remeasured on 2026-10-18 (UTC), after a round of backoffice review fixes. A
response body that breaks off after its headers is now the same translated
network error as a connection that never opened, which `api/client.ts` adds
to the entry; the leaderboard panel's own copy of the abort check gave way
to `lib/abort.ts`. 205.61 kB to open the chat (179.19 JS + 26.41 CSS), up
0.02 kB; the build's estimate is still 206.32 kB. The backoffice's error
wording, load and delete skeletons and model editor were consolidated inside
its own chunk: 170.86 kB plus 15.24 kB of stylesheet. The Chinese dictionary
is 51.63 kB with one more security-log reason; the other lazy chunks are
unchanged.

Remeasured on 2026-10-18 (UTC), after a pass over the stylesheets: rules that no
element matched, declarations a later rule had already overridden, and a second
copy of the full-screen grid are gone, and the gap between 1100px and 1101px in
the layout breakpoints is closed, so a fractional viewport such as 1100.5px gets
the overlay it was missing. 202.02 kB to open the chat (179.23 JS + 22.79 CSS),
down 0.08 kB; the build's estimate is 202.65 kB, 1.35 kB under the bundle test's
204 kB budget. The backoffice stylesheet is 15.21 kB on the wire, and the binary
still rounds to 27.10 MB.

Remeasured on 2026-10-18 (UTC), after the front page's and the landing
page's stylesheets moved out of the entry: `_front.scss` and the new
`_landing.scss` are imported by their views, so they arrive as
`FrontPage-*.css` and `LandingView-*.css` with those chunks. 202.10 kB to open
the chat (179.23 JS + 22.87 CSS), down 3.31 kB; the build's estimate is
202.72 kB, and the bundle test's budget is ratcheted from 207 kB to 204 kB.
The front page is now 4.13 kB plus 3.89 kB of stylesheet, which is
0.57 kB more in all for its visitors than when the sheet rode in the entry,
and the landing page 3.12 kB plus 0.62 kB. Everything else unchanged. The
binary was not rebuilt for this; its figure is the one below.

Remeasured on 2026-10-18 (UTC), after a second round of stylesheet merges:
the three identical entrance keyframes are one (`oaRise`), the easing curves
are `--ai-ease-*` tokens, the settings panel no longer restates the field
rule, and a few dead rules and class names are gone. 205.41 kB to open the
chat (179.16 JS + 26.25 CSS), down 0.05 kB; the build's estimate is
206.10 kB, 0.90 kB under the bundle test's 207 kB. Backoffice 170.53 kB plus
15.22 kB of stylesheet, terminal 8.05 kB plus 1.67 kB, Chinese dictionary
51.60 kB, the other lazy chunks unchanged. The binary was not rebuilt for
this; its figure is the one below.

Remeasured on 2026-10-18 (UTC), after a round of stylesheet merges: the
repeated note box, text column, picture frame, empty line and pill-switch
option are each written once, the workspace's duplicate page-slide pins and
two copies of the spinner's turn are gone, and the rail's project rules moved
back into `_chat.scss`. 205.46 kB to open the chat (179.18 JS + 26.28 CSS),
down 0.13 kB; the build's estimate is 206.17 kB, 0.83 kB under the bundle
test's 207 kB. Backoffice 170.54 kB plus 15.23 kB of stylesheet, terminal
8.05 kB plus 1.65 kB, Chinese dictionary 51.60 kB, the other lazy chunks
unchanged. The binary was not rebuilt for this; its figure is the one below.

Remeasured on 2026-10-18 (UTC), with the backoffice's Chinese split out of
the Chinese dictionary. The 1658 keys only the backoffice says had their
English moved into the backoffice's chunk already, but their Chinese still
travelled in `i18n.zh`, so every Chinese reader fetched the backoffice's
words to open a conversation. They are now `i18n.admin.zh.ts`, a chunk of its
own rather than a part of the backoffice's, so an English-reading
administrator does not fetch them either: the Chinese dictionary is 20.30 kB
(from 51.60 kB) and the backoffice's Chinese 33.13 kB, fetched before the
backoffice's first render for a Chinese reader and before the switch for an
administrator who picks Chinese inside it. The loader that does this is in
the entry: 205.74 kB to open the chat (179.32 JS + 26.41 CSS), up 0.15 kB;
the build's estimate is 206.46 kB, 0.54 kB under the bundle test's 207 kB.
Backoffice 170.56 kB plus 15.24 kB of stylesheet, the other lazy chunks
unchanged. The build emits eleven files besides the plugins'. The binary is
27.10 MB (23.40 MB without SQLite), built the same way as below.

Remeasured on 2026-10-18 (UTC), after the billing and operations review
fixes were merged. Refusals from feedback, announcements, backup and import
now carry codes the interface translates, quoting their limits from the
answer's details, and the reader's sentences for them sit in the entry's
dictionary because `lib/api-error.ts` names them. 205.59 kB to open the chat
(179.18 JS + 26.41 CSS), up 0.62 kB; the build's estimate is 206.32 kB,
0.68 kB under the bundle test's 207 kB. Backoffice 170.57 kB plus 15.24 kB of
stylesheet, Chinese dictionary 51.60 kB, the other lazy chunks unchanged. The
binary is 27.10 MB (23.40 MB without SQLite), built the same way as below.

Remeasured on 2026-10-18 (UTC), after a round of review fixes and three
splits of the entry. The English only the backoffice says (1658 keys) moved out
of `i18n.ts` into `i18n.admin.ts`, which the backoffice's chunk carries; the
rules only the backoffice draws moved out of the entry's stylesheet into
`styles/admin.scss`, emitted as `AdminPage-*.css`; and the terminal's rules
followed into `TerminalPanel-*.css`. 204.97 kB to open the chat (178.56 JS +
26.41 CSS), down 42.32 kB from 247.29 kB; the build's estimate is 205.69 kB,
down from 248.63 kB and 1.31 kB under the bundle test's budget, ratcheted to 207 kB
behind it. The reader who opens the backoffice pays for that instead: its
chunk is 170.59 kB plus 15.24 kB of stylesheet (from 140.69 kB with none). The
terminal is 8.05 kB plus 1.63 kB of stylesheet, the Chinese dictionary
51.19 kB, math 3.79 kB (formula results are now cached by source), front page
4.14 kB, landing page 3.12 kB (it shares the chat's stream reader,
`api/sse.ts`, instead of carrying its own). The build emits ten files besides
the plugins'. The binary is 27.09 MB (23.39 MB without SQLite), built the same
way as below. Lazy chunks are measured as the server sends them, through
`httpx.Compress`.

Remeasured on 2026-10-16 (UTC), with shared quota pools added. Their
backoffice words load with the backoffice (views/admin/pool-text.ts); what an
account sees of a pool is in the English dictionary. That alone took the
build's estimate to 250.14 kB, so the shared stylesheet was swept for rules no
template, script or plugin names any more — 97 of them, among them a
settings drawer, a model detector, a plugin guide and ranking and facts
layouts that nothing draws — along with five dead dictionary entries and an
unused component. 247.29 kB to open the chat (205.98 JS + 41.31 CSS), down
1.15 kB; the build's estimate is 248.63 kB, 1.37 kB under the budget. Chinese
dictionary 51.01 kB, backoffice 140.69 kB (the pool's screen and words), the
other lazy chunks unchanged. The binary is 27.08 MB (23.38 MB without SQLite),
built the same way as below.

Remeasured on 2026-10-16 (UTC), with the administrators' audit trail added. Its
styles are in the shared stylesheet; its words, all but the page's name, load
with the backoffice (views/admin/audit-text.ts), because in the English
dictionary they took the build's estimate to 251.14 kB, over the 250 kB the
bundle test holds it to. 248.44 kB to open the chat (205.80 JS + 42.64 CSS), up
0.68 kB; the build's estimate is 249.83 kB, 0.17 kB under that budget. Chinese
dictionary 51.03 kB, backoffice 137.60 kB, the other lazy chunks unchanged. The binary is 27.00 MB (23.29 MB without SQLite), built
the same way as below.

Remeasured on 2026-10-15 (UTC), from this release's source with Go 1.27.2. The first
paint is measured as the server sends it: the bytes of the two entry files
through the same compressor, read back from the built binary with
`Accept-Encoding: gzip`. Go's default compression level sent 258.70 kB for those
two files, 4.6% more, because the default runs the fast matcher and level 9 runs
the lazy one zlib uses; the server now uses level 9. The build's gzip column is
zlib's default level and is kept as the build's estimate, not as a transfer
size. The lazy chunks sent (gzip at level 9): Chinese dictionary 50.97 kB,
backoffice 130.11 kB, terminal 8.25 kB, math 3.69 kB, front page 4.12 kB, landing
page 3.31 kB. The binary is 26.86 MB (23.16 MB without SQLite). The
2026-10-12 figures predate this release's changes to the frontend and to
the server, which is why the binary and the bundle both moved.

Remeasured on 2026-10-12 (UTC), after the second audit's fixes were merged:
the dictionary carries the new refusals and the settings controls show their
keys. 243.11 kB (200.79 kB JS + 42.32 kB CSS), up 0.08 kB from the figure
below; the Chinese dictionary is 48.80 kB, the backoffice chunk 126.35 kB and
the terminal 7.54 kB. The binary is 26.43 MB (22.72 MB without SQLite), built
with Go 1.27.1 for Linux amd64 with -trimpath and -s -w; the same build of the
commit before these fixes is 26.33 MB, so they add 0.10 MB.

Remeasured on 2026-10-12 (UTC), after the review of the security fixes. The
settings pages now send only the keys they changed, the terminal keeps its
password-bearing lines out of history, and the chat's Markdown parser bounds its
nesting. 243.03 kB (200.71 kB JS + 42.32 kB CSS), up 0.05 kB from the figure
below, from the build's gzip column. The backoffice chunk is 126.35 kB, up
0.35 kB, and the terminal 7.54 kB. The binary figure stands: the frontend grew by
about a kilobyte before compression.

Built with Go 1.27.2 from the merged third audit round onward, which carries the standard library's fixes for the advisories `govulncheck` reaches from this code; the figures above were last measured before that toolchain move and the remembered-browser cookie change, which together moved the binary by about 0.02 MB.

Remeasured on 2026-10-10 (UTC), after providers took several API keys and the
model editor several detected models at once: the dictionary carries the new
strings and the icon set an undo arrow. 242.98 kB (200.67 kB JS + 42.31 kB
CSS), up 0.78 kB from the figure below. The backoffice chunk is 126.00 kB and
the Chinese dictionary 48.76 kB. The binary moved by a few kilobytes and its
figure stands.

Remeasured on 2026-10-10 (UTC), after the last of that day's review fixes:
/v1 bodies are read at most four at a time per account and get their read window
when their turn comes, a short upload no longer holds its connection, a bonus
revoked mid-request stays revoked, and only a super administrator chooses a new
provider's address. 242.20 kB (199.95 kB JS + 42.25 kB CSS), up 0.09 kB from the
figure below. The backoffice chunk is 124.75 kB and the Chinese dictionary
48.53 kB. The binary is 26.30 MB (22.61 MB without SQLite), up 0.02 MB, built
the same way.

Remeasured on 2026-10-10 (UTC), after this day's review fixes on the sign-in
and binding paths: console password entry and provider sign-in ask the login
guards, the details form asks them again before it completes a sign-in, invite
guesses are counted per address before any paid check runs, and binding a
provider asks for the account's password, or for a sign-in made in the last
fifteen minutes, first. 242.11 kB (199.86 kB JS + 42.25 kB CSS) from the
build's gzip column, up 0.53 kB from the figure below. The backoffice chunk is
124.75 kB and the Chinese dictionary 48.52 kB. The binary is 26.28 MB (22.58 MB
without SQLite), up 0.02 MB, built the same way as the figure below
(`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, `-trimpath`, `-ldflags "-s -w"`).

Remeasured on 2026-10-10 (UTC), after the second round of that day's fixes
merged: banning became its own action with a reason, the backoffice's account
menu opens its panels beside it (and the connect link returns there), and the
plugin install form sends only the keys the viewer may write. 241.58 kB
(199.33 kB JS + 42.25 kB CSS) from the build's gzip column, up 1.09 kB from the
figure below, nearly all of it the panels. The backoffice chunk is 124.74 kB
and the Chinese dictionary 48.46 kB. The binary is 26.27 MB (22.57 MB without
SQLite), up 0.08 MB, built the same way as the figure below
(`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, `-trimpath`, `-ldflags "-s -w"`).

Remeasured on 2026-10-10 (UTC), after the security fixes of that day: sign-out
now clears the chat, draft and project stores, the markdown parser scans
headings and code spans linearly, provider sign-up carries its proof of work,
and the OIDC, backup and plugin-install forms explain their new refusals:
240.49 kB (198.31 kB JS + 42.18 kB CSS), up 1.36 kB, from the build's gzip
column. The backoffice chunk is 123.81 kB and the Chinese dictionary 48.20 kB.
The binary is 26.19 MB (22.49 MB without SQLite), up 0.09 MB, measured as the
difference between this tree and the previous one built the same way.

Remeasured on 2026-10-09 (UTC), after the backoffice learned of newer releases
(`GET /api/admin/update`, its dialog and the dashboard notices): 239.13 kB
(196.95 kB JS + 42.18 kB CSS), up 0.54 kB, read from the build's own gzip
column as the figures below were. The backoffice chunk is 123.60 kB and the
Chinese dictionary 47.93 kB. The binary is 26.10 MB (22.40 MB without
SQLite), up 0.03 MB.

Remeasured on 2026-10-09 (UTC), after the work surface was removed — the
mode switch, the tool-call rows and the console broker behind them: 238.59 kB
(196.56 kB JS + 42.03 kB CSS), down 1.15 kB from the figure below. The
backoffice chunk is 122.46 kB, the Chinese dictionary 47.53 kB and the
terminal 7.53 kB. The binary is 26.07 MB (22.37 MB without SQLite), down from
26.11 MB.

Remeasured on 2026-10-09 (UTC), after the security fixes of that day (asking
for the current password before two-step sign-in is switched on or the address
moves, the terminal's history keeping no secrets, a plugin's settings drawing
only the keys the server showed): 239.74 kB (197.64 kB JS + 42.10 kB CSS), up
0.69 kB from 239.05 kB at the commit before, measured the same way. That
commit was already 0.33 kB above the figure recorded here, from changes that
did not remeasure. The backoffice chunk is 122.15 kB, the Chinese dictionary
47.86 kB and the terminal 7.55 kB. The binary is 26.11 MB (22.41 MB without
SQLite), up from 26.05 MB at the commit before, built with Go 1.27.1.

Remeasured on 2026-10-07 (UTC), after a plugin's panel could list entries an
operator wrote, each opening its own form behind the instance's own human
check, and an action card could ask for numbers, switches, paragraphs and
rows (`PluginUserControls`, `PluginActionControl`): 238.72 kB (196.65 kB JS +
42.07 kB CSS), up 2.33 kB from 236.39 kB, measured the same way. The panel
now draws the proof-of-work solver and the Turnstile widget, both already in
the main graph for sign-up. The backoffice chunk is 121.88 kB and the Chinese
dictionary 47.66 kB. The binary was not remeasured.

Remeasured on 2026-10-07 (UTC), after an operator could set the site's own
theme and a background for the signed-in interface, each variant a picture or
a page of HTML (`OaBackdrop`, the theme layering in `theme/theme.ts`):
236.39 kB (194.75 kB JS + 41.64 kB CSS), up 2.37 kB from 234.02 kB, measured
the same way; most of the CSS is the backoffice's background stage, which
lives in the shared stylesheet like every other surface. The backoffice chunk
is 120.31 kB and the Chinese dictionary 47.56 kB. The binary was not remeasured.

Remeasured on 2026-10-07 (UTC), after plugins could bring a panel of their
own for everybody signed in (`PluginUserPanel`, entered from the account menu):
234.02 kB (193.18 kB JS + 40.84 kB CSS), up 1.87 kB from 232.15 kB at the
commit before, measured the same way — gzip -9 of the entry script and
stylesheet. The panel is in the main graph rather than a chunk of its own
because the bundle test counts the files, and it is small. The binary was not
remeasured.

Remeasured on 2026-10-04 (UTC), after the list screens learned to tick several
rows and act on them (`OaBulkBar`, `useBulk`, the selection column of
`OaTable`). The first paint is 231.51 kB (190.74 kB JS + 40.77 kB CSS), up 0.89
kB from 230.62 kB at the commit before — which was itself up from the figure
below, the screens added since not having been remeasured. The selection column
is in the shared table; the bar and the composable are only in the backoffice
chunk, which is now 115.40 kB (from 113.15 kB). The Chinese pack is 46.52 kB.
The binary was not remeasured.

Remeasured on 2026-10-01 (UTC), after the grouped backoffice pages were centred
under their headings, the sign-in providers made rows of their card and the
login backgrounds four thumbnails: 229.26 kB (189.47 kB JS + 39.79 kB CSS); the
backoffice chunk is 111.45 kB.

Remeasured on 2026-10-01 (UTC), earlier the same day, after the API keys screen
learned to carry a plugin's notice and a confirmation that is answered by
typing (`keyIssuing`, `OaTypedConfirm`). The first paint is 229.13 kB (189.47
kB JS + 39.66 kB CSS), up 0.87 kB: the dialog, the gate in front of Create, and
the two declarations' types. The backoffice chunk did not move (111.26 kB). The
Linux amd64 binary is 25,862,304 bytes, or 22,159,520 with `-tags nosqlite`,
up 4 kB.

Remeasured on 2026-10-01 (UTC), after the settings and the backoffice were
redrawn as titled groups of rows. The first paint is 228.26 kB (188.66 kB JS +
39.60 kB CSS), down 0.55 kB: the two settings screens that became rows are
shorter than the flat panels they replaced, and the stylesheet lost the four
tiles of the backoffice's category bar (now a row of pills) and the two-column
card grid more than it gained the group and row rules. The backoffice chunk is
111.26 kB (from 111.78), the plugin list being one group of rows where it was
a card each. The Linux amd64 binary is unchanged at 25,858,208 bytes, or
22,155,424 with `-tags nosqlite`.

Remeasured on 2026-09-30 (UTC), after the bonus bars and the daily check-in.
The Linux amd64 binary measures 25,858,208 bytes, or 22,155,424 with
`-tags nosqlite` (Go 1.27.1), up 0.29 MB: two packages of Go (`bonus`,
`checkin`), a migration and the frontend they come with. Memory and start-up
were not re-measured: nothing was added that runs at idle beyond the sweep that
already runs. The first paint is 228.81 kB (188.87 kB JS + 39.94 kB CSS), up
5.31 kB: the two panels drawn on the usage screen and the fold that wraps each
of its sections, the notice strip and the text that opens from it, the
notification wording, and the English strings for those screens, which the core dictionary keeps in the entry like every other. The backoffice chunk is 111.78 kB (from 107.58),
the page that edits bars, grants and check-in rewards; the Chinese dictionary
is 46.24 kB (from 44.37); the terminal and the maths renderer did not move
(7.22 and 3.61 kB) and the front page is 3.95 kB.

Remeasured on 2026-09-30 (UTC), before that, after plugins became packages that are
dragged into the backoffice and run as WebAssembly. The Linux amd64 binary
measures 25,567,392 bytes, or 21,860,512 with `-tags nosqlite` (Go 1.27.1),
up 2.85 MB from the core alone: that is wazero, the fourth direct Go
dependency and the one that makes a plugin installable without a rebuild. It
is pure Go — no cgo, so the binary stays static and cross-compiles — and it
is a fixed cost of the plugin runtime whether or not an instance ever installs
a package. Nothing else on the server side moved: idle resident memory with no
package installed is 0.8 MB above the previous build (29.4 to 30.2 MB, median
of five, macOS arm64 — the ~16 MB in the table was taken on another host and is
not restated), and cold start to serving is unchanged. A package that is
installed and enabled costs about 60 MB while its code is compiled — three
Axis AI packages of ~5 MB of WebAssembly each took the process from 28 to 212 MB
of physical memory — and a backend compiles when a call needs it and gives the
code back after three idle minutes, so an instance that is not being used is at
65 MB with those three installed, and the first call after that pays a compile
of about 0.7 s; each call is then a fresh instance (3 to 5 ms). The plugin
runtime's documentation says so where the operator reads it. The first paint is 223.50 kB (184.31 kB JS + 39.19
kB CSS), up 1.47 kB: the loader that imports a plugin's browser module when
`/api/site` names one, the host object the module is handed, and the install
dialog's English strings, which the core dictionary keeps in the entry like
every other. The upload panel, the permission dialog and the update flow are in the backoffice chunk,
now 107.58 kB (from 105.95); the Chinese dictionary is 44.37 kB (from 43.78),
the terminal 7.22 kB, the maths renderer 3.61 kB and the front page 3.96 kB.

Remeasured on 2026-09-30 (UTC), before that, after the plugins this repository
carried moved out to the instance that runs them. The first paint is 222.03 kB (183.16 kB JS
+ 38.87 kB CSS): the JavaScript is 0.58 kB smaller, and the CSS 0.90 kB larger
because the last remeasure predates the plugins screen's upload panel and the
backoffice styles that came with it, which this figure now counts. The
backoffice chunk is 105.95 kB, the Chinese dictionary 43.78 kB, the terminal
7.22 kB, the maths renderer 3.61 kB and the front page 3.96 kB; there is no
plugin chunk, since there is no plugin. The Linux amd64 binary measures
22,720,672 bytes, or 19,009,696 with `-tags nosqlite` (Go 1.27.1) — the core
alone, which is now also the default build.

Remeasured on 2026-09-29 (UTC), after plugins became installable from the
backoffice. The first paint is 221.71 kB (183.74 kB JS + 37.97 kB CSS), up
0.99 kB: the plugins screen's English strings, which the core dictionary
keeps in the entry like every other, the puzzle glyph, and the session's
re-read of `/api/site` after a plugin changes state. The screen itself and
the generic page a plugin's own sub-page is drawn with are in the backoffice
chunk, now 102.96 kB; the Chinese dictionary is 44.06 kB, `qqgroup` 3.85 kB
and `riskcontrol` 2.29 kB. The binary measures 22,864,135 bytes with both
plugins and 22,749,447 with none (19,157,255 and 19,042,567 with
`-tags nosqlite`; Go 1.27.0) — the plugin manager, its routes and its console
commands are core, since a build without any plugin still has the screen
that says so.

Remeasured earlier on 2026-09-29 (UTC), after the QQ-group and risk-control features
moved out of the core into plugins (`plugins/qqgroup`, `plugins/riskcontrol`;
see `docs/architecture/plugins.md`). The first paint is 220.72 kB (182.76 kB JS
+ 37.96 kB CSS), down 0.58 kB from the tree before the move: the two features'
screens and strings left the entry, and the plugin registry and the
declarative renderers that replace them arrived in it. Each plugin is a chunk
of its own, fetched only by an instance whose server names it — 3.73 kB for
`qqgroup`, 2.28 kB for `riskcontrol`. The backoffice chunk is 99.94 kB and the
Chinese dictionary 43.22 kB. The Linux amd64 binary measures 22,659,232 bytes
with both plugins and 22,552,736 with none (18,948,256 and 18,841,760 with
`-tags nosqlite`; Go 1.27.0). Gzip figures are Vite's, in decimal kB.

Remeasured on 2026-09-26 (UTC), after adding both email verification methods,
administrator SMTP and UserCheck configuration, and registration screening.
That main-branch build measured 202.65 kB on the first paint and 21,766,304
bytes with SQLite or 18,055,328 bytes with `-tags nosqlite` for Linux amd64
(Go 1.27.1).

Remeasured on 2026-09-27 (UTC) after adding the user leaderboard and public
front page to that tree. The combined build measures 210.44 kB on the first
paint, up 7.79 kB from main; the leaderboard panel and its English strings
account for most of the increase because the panel is imported with the other
chat columns. The front page stays in its own 3.96 kB chunk. The Linux amd64
binary measures 21,844,128 bytes with SQLite and 18,137,248 bytes with
`-tags nosqlite` (Go 1.27.1). Gzip figures are decimal kB.

Remeasured on 2026-09-27 (UTC) after adding scheduled, S3-compatible instance
backups. The first paint is 211.37 kB (173.49 kB JS + 37.88 kB CSS), up 0.93
kB from the PR #24 tree. The administration chunk is 93.45 kB, including the
backup settings; the Chinese dictionary is 40.30 kB. The Linux amd64 binary
measures 22,208,672 bytes with SQLite and 18,501,792 bytes with
`-tags nosqlite` (Go 1.27.1). Three idle loops write request logs, run cleanup,
and check the backup schedule. Gzip figures are decimal kB.

Remeasured on 2026-09-27 (UTC) after adding bounded recent-registration
cohort review. The frontend is unchanged. The Linux amd64 binary measures
22,225,056 bytes with SQLite and 18,514,080 bytes with `-tags nosqlite`
(Go 1.27.1).

Remeasured once more on 2026-09-25 (UTC), for the invite-claim flow the first
pass over invite codes below had not yet reached: the existing-account claim
box and its every-N progress line in the settings' invites section, the
admin invites table's partner and claims columns, the new i18n keys both of
those need in `en` and `zh`, and the signed-in-visitor redirect from
`/register?invite=` to the settings claim box. The first paint grew by
1.45 kB (1.43 JS, 0.02 CSS). The backoffice chunk grew
by 1.29 kB to 83.97 kB for the partner/claims columns, and the Chinese
dictionary to 34.80 kB. The binary grew by 61 kB with SQLite (21,430,432
bytes) and 66 kB without (17,719,456) — the larger embedded frontend, Go
1.27.1.

Remeasured on 2026-09-28 (UTC), after adding the "require OIDC binding for
every account" policy and its forced-bind screen (`BindOIDCView.vue`, imported
statically the way `TwoFactorEnrolView.vue` is, for the same reason: it is
reached from the same router guard, before the chat is known to be usable).
The chat payload grew to 218.39 kB (180.54 kB JS + 37.85 kB CSS) — mostly the
new screen's own markup and the account payload's extra field. The admin
chunk grew to 97.40 kB for the new switch on the security page, and the
Chinese dictionary to 43.01 kB. The bundle remains seven files. The Linux
amd64 binary grew by 8 KB to 22,425,760 bytes with SQLite and 18,710,688 bytes
with `-tags nosqlite`, Go 1.27.1. No new dependency, no migration: the policy
reads the same `oauth_identities` table Connect and Disconnect already use.

Remeasured on 2026-09-27 (UTC), with the full-instance backup page and the
concurrent auth-card-position change in the same working tree. The chat
payload is 201.42 kB (167.05 JS + 34.36 CSS); the Chinese dictionary is 36.44
kB, the admin chunk is 89.72 kB, the terminal is 7.22 kB, and math is 3.61
kB. The bundle remains six files. The Linux amd64 binary is 21,930,144 bytes
with SQLite and 18,223,264 bytes with `-tags nosqlite`, built with Go
1.27.1. The project still has three direct Go dependencies and four frontend
runtime dependencies.

Remeasured for invite codes on 2026-09-25 (UTC): the first paint grew by
3.02 kB (3.01 JS, 0.01 CSS) — the invite field on the
sign-up and complete-sign-up cards, which are the first paint for anybody
signed out, and the invites section of the settings, which are columns over
the chat rather than a chunk of their own. The backoffice grew by 3.81 kB to
82.68 kB for its new tab, and the Chinese dictionary to 34.18 kB. The binary
grew by 188 kB with SQLite (21,368,992 bytes) and 184 kB without
(17,653,920), Go 1.27.1.

Remeasured once more on 2026-09-25 (UTC), for the notification bell and its
toasts, the signed-in devices list and the new-device notice: the first
paint grew by 7.27 kB (6.92 JS, 0.35 CSS). All of it is
there on purpose — the toasts and the bell are drawn over the chat for
anybody signed in, and the devices list is part of the security settings,
which are columns over the same page rather than a chunk of their own. The
backoffice grew by 0.74 kB to 78.87 kB and the Chinese dictionary to 32.74
kB. The binary grew by 168 kB with SQLite (21,180,576 bytes) and 168 kB
without (17,469,600), Go 1.27.1.

Remeasured again earlier on 2026-09-25 (UTC), after the backoffice's own code
at its door, the security settings' redesign, the safe-mode fixes and the
configurable browser title and web app manifest: the first paint grew by
1.92 kB (1.37 JS, 0.55 CSS) — the new English strings
and the redesigned settings card, mostly; the door and the manifest's form
live in the backoffice chunk, which grew by 2.67 kB to 78.13 kB. The Chinese
dictionary grew to 31.76 kB. The binary grew by 127 kB with SQLite (21,012,640
bytes) and 127 kB without (17,301,664), Go 1.27.1.

Remeasured on 2026-09-25 (UTC) for two-step verification, against the commit
before it rebuilt the same way. That commit was already 0.87 kB above the
figure recorded below — the backoffice's safe mode had not been remeasured —
at 169.79 kB (140.88 JS + 28.91 CSS). Two-step verification adds 6.95 kB to
the first paint: 6.44 kB of JS and 0.51 kB of CSS. All of it sits there on
purpose. The code step is part of the sign-in card, which is the first paint
for anybody signed out; the setup wizard is drawn by the security settings,
by the screen a policy holds an account at, and by the backoffice's gate, and
the first two are in the main graph already; and roughly a third of the JS is
English strings, which stay in `en` because that is the type the Chinese
dictionary is checked against. Splitting the wizard into a chunk of its own
would save a couple of kilobytes and add the seventh file `test/bundle.test.ts`
is there to question — a trade not taken for a screen people open once. The
QR code is drawn by the server, in `internal/qr`, so no encoder rides on the
first paint at all. The backoffice chunk grew by 1.76 kB to 75.46 kB and the
Chinese dictionary by 2.02 kB to 30.78 kB.

The binary grew by 197 kB with SQLite and 193 kB without it (20,885,664 and
17,174,688 bytes, Go 1.27.1): the TOTP and QR packages, the second sign-in
step and its policy, the terminal's `2fa` commands, and the larger embedded
frontend. No dependency was added — TOTP is `crypto/hmac` and `crypto/sha1`,
the secrets are sealed with the existing `internal/secret`, and the SSH second
step is `golang.org/x/crypto/ssh`'s keyboard-interactive, already linked.

The 2026-09-24 stream handoff fix adds 0.03 kB of gzipped chat JavaScript;
the CSS and separately loaded chunks are unchanged. The wire figures above
and below include that change.

Remeasured again later on 2026-09-24 (UTC), when the terminal moved out of
the backoffice into every account's menu. The first paint grew by 0.09 kB:
the menu entry and its icon, the route, and the flag that decides whether to
show it; the CSS shrank by 0.04 kB because the terminal's narrow-screen
gutter went with the backoffice layout it belonged to. The terminal itself —
7.31 kB — became a chunk of its own rather than landing on the first paint:
every account may open it, but few ever will, so it is fetched by the reader
who clicks it and by nobody else. That is the sixth file `test/bundle.test.ts`
now expects. The backoffice chunk lost the same code and fell by 6.63 kB to
72.51 kB. The binary grew by 37 kB with and without SQLite alike: the new
commands, the group switch and its migration. Built with Go 1.27.1
(20,676,768 bytes with SQLite; 16,969,888 without).

Earlier the same day, after the usage analytics (who uses which
model, a user × model cross-table, a weekday × hour heatmap) and a pass over
the alignment of the backoffice's and the chat home's controls. Measured
against the commit before that work, which was itself already 1.19 kB above
the figure below — three merged contributions had not been remeasured — the
first paint grew by 4.04 kB: 1.45 kB of JS, mostly the English strings the new
screens need, and 2.59 kB of CSS. The CSS is the honest cost of an unsplit
stylesheet: the charts' rules are admin-only, and they reach every reader
because there is one stylesheet. The backoffice chunk grew by 9.19 kB to
79.14 kB and the Chinese dictionary by 1.11 kB to 28.77 kB, neither of which a
non-administrator reading in English fetches. The binary grew by 86 kB, the
same 86 kB with `-tags nosqlite`: the new queries and the larger embedded
frontend, no new dependency. Built with Go 1.27.1 (20,639,904 bytes with
SQLite; 16,928,928 without).

The bundle and binaries were remeasured on 2026-09-20 (UTC), after three
contributions landed together: importing an API key into CC Switch in one
click, the Image Lab's reference images and history gallery, and the two usage
screens re-reading themselves while open. The chat payload is 28.57 kB above
the existing target; that target is unchanged. It grew by 3.22 kB over the
figure recorded earlier the same day — 2.91 kB of JS and 0.31 kB of CSS.

Most of that is the Image Lab. Its gallery, lightbox and reference-image
handling sit on the first paint because the panel already did, and this is the
screen where they belong; route-level splitting is off for everything but the
backoffice, and turning it on for one view is the careful job named below.
The other two are nearly free by comparison: the CC Switch link builder is one
37-line module with no runtime of its own, and the usage refresh reuses
`useIntervalFn`, which `@vueuse/core` was already carrying. The backoffice
chunk grew by 0.12 kB and the Chinese dictionary by 0.51 kB, which nobody
reading in English fetches.

The binary grew by 49 kB, and by the same 49 kB with `-tags nosqlite`, which
is how you can tell it is this project's own code rather than anything pulled
in underneath it: the image-generation store, its migration and the multipart
handling for reference images. No dependency was added on either side — the
same three direct Go dependencies as before, and the same four on the
frontend. The identity tokens are still signed RS256 with `crypto/rsa`,
`crypto/x509` and `encoding/pem` from the standard library, because the point
of speaking OpenID Connect is that software written by somebody else can
verify one without being configured specially.

The earlier administrative console — the terminal section and its SSH
transport — is also admin-only code, and all 8.35 kB of its frontend landed in the backoffice
chunk, which nobody who cannot open it ever fetches. What reached the first
paint is the two things this project deliberately does not split: its English
strings, because `en` in `i18n.ts` is the type that makes the Chinese
dictionary provably complete, and its stylesheet, because there was one then. Those
are 0.97 kB of JS and 0.86 kB of CSS. Splitting either is the careful job named below, not
something to do while adding a screen. Both have been split since: the
backoffice's English and its stylesheet now travel in its chunk, and so do the
terminal's, the front page's and the landing page's stylesheets.

The console had added 1.07 MB, all of it `golang.org/x/crypto/ssh`. That is a
package of a module `go.mod` already required for Argon2id, so it adds no
dependency — but it is a megabyte of code that only runs when
`OBSIDIAN_SSH_ADDR` is set, and it is linked in either way.
Binary sizes use Go 1.27.0,
Linux amd64, `-trimpath -ldflags "-s -w"`; transfer sizes are gzip-compressed
JS and CSS in decimal kB, with totals rounded after summing. Binary sizes
are decimal MB (20,476,064 bytes with SQLite; 16,769,184 bytes without it).

The target moved with the interface. It was < 80 kB while the frontend was
hand-written DOM calls, and 71.6 kB against it; adopting Vue put roughly 45 kB
of framework on the first paint and no amount of splitting takes that back,
because it is needed to draw anything at all. Naming the new figure is more
honest than leaving a target the build cannot meet — the number to watch now
is whether this project's own code grows, not whether the framework does. It
moved from 130 to 135 kB when the measured bundle reached 131.05 kB rather
than leaving a target the shipped usage controls no longer met.

The pieces fetched only when needed are split off: the administration
backoffice (with its own English and its own stylesheet), the terminal (with
its stylesheet), the Chinese dictionary, the backoffice's Chinese, the LaTeX
renderer, the public front
page, and the landing page (the intro or trial a signed-out visitor sees on an
instance that chose one), each of those last two with its stylesheet. The vendors' model marks, the
account menu's content and stylesheet, and the folder list's content and
stylesheet, and the model details and their stylesheet are optional chunks too.
What each reader actually downloads, as the server sends it (2026-11-14):

| | gzip | brotli |
| --- | --- | --- |
| English, not an administrator | 209.16 kB | 175.79 kB |
| Chinese, not an administrator | 230.26 kB | 193.33 kB |
| …and a conversation containing a formula | 234.02 kB | 196.59 kB |
| Chinese administrator, backoffice open | 465.99 kB | 384.25 kB |
| Anybody, once they open the terminal | +9.74 kB | +8.76 kB |
| A visitor to an instance whose front door is the front page | +8.06 kB | +7.08 kB |
| A signed-out visitor to an instance whose front door is the intro or trial | +3.74 kB | +3.25 kB |

Provider sign-up completion adds 2.48 kB gzip / 2.20 kB brotli only when opened.

The baseline excludes the optional account menu, folder list and model marks.
Accounts with folders fetch the folder chunk after the list is read, and the
menu chunk is added if an administrator enters the backoffice through it.
Opening model tiles adds 6.27 kB gzip / 5.63 kB brotli of vendor marks.

Route-level splitting would shave the first paint further and is deliberately
switched off for everything but the backoffice and the terminal: /settings, /keys, /usage and
/about are columns over a chat that is already on screen, so a chunk each buys
a round trip in the middle of a click to defer bytes the reader was going to
fetch anyway.
The stylesheet is split by the classes a rule needs, not by file: a rule goes
to the backoffice's stylesheet (`styles/admin.scss`, emitted as
`AdminPage-*.css`) only if every selector in it needs a class no other chunk
renders, and `test/bundle.test.ts` checks every one against the built output.
`_surfaces.scss` stays in the entry, because it carries the shared design
system — panels, fields, tables, the About screen. The terminal's rules arrive
with the terminal in `TerminalPanel-*.css`, the front page's in
`FrontPage-*.css` and the landing page's in `LandingView-*.css`. Each of those
three is a stylesheet the browser fetches after the chunk's script is asked
for and before it runs, so the reader who opens the terminal, or a signed-out
visitor whose front door is the front page or the intro or trial, waits one
more serial round trip before that screen draws. That is the trade the
backoffice made first: the few readers who open such a screen pay a round
trip so that every first paint stops carrying its rules. The one rule the front page and the
landing page share, `.oa-landing-brand`, stays in the entry, because neither
chunk can reach the other's stylesheet.

These are transferred sizes. The server compresses its own responses, because
the deployment this document assumes has nothing in front of it to do that
instead: 136 kB of JavaScript leaves as 47, and 70 kB of CSS as 13. The
frontend's scripts, stylesheets and shell were compressed when they were built
and are sent as they are, with `Content-Encoding`, `Vary: Accept-Encoding` and
a tag per coding, and the compressor leaves an encoded body alone; it still
handles everything else. The allowlist in `httpx.Compress` is what keeps the event stream out of it — a
streamed answer pushed through a compressor arrives when the buffer fills
rather than when the model produced a word, and nothing in any log would say
so.

Connection pools: SQLite 4, Postgres 10. Neither is a bottleneck at this
scale — a turn spends its time waiting on a provider, not on the database.

---

## 5. Database schema

Portable between SQLite and PostgreSQL by construction:

- **IDs are `TEXT`** — ULIDs generated in Go. Lexicographically sortable, so
  `ORDER BY id` is chronological and index-friendly; no `SERIAL` vs
  `AUTOINCREMENT` split, and no enumerable integers to walk in an IDOR probe.
- **Timestamps are `BIGINT`** — Unix epoch milliseconds. Identical semantics
  in both engines, and window queries are plain integer comparisons.
- **Booleans are `BOOLEAN`** (SQLite stores 0/1; the driver handles it).
- **Money-ish values are `DOUBLE PRECISION` / `REAL`** for credits.
- No engine-specific types, no `JSONB`, no arrays. JSON payloads are `TEXT`.

Migrations are numbered `.sql` files applied in order inside a transaction,
tracked in `schema_migrations`. Nothing mutates schema at boot beyond running
pending migrations.

### Tables

```
users                id, username, username_lower*, email, email_lower*,
                     password_hash, nickname, avatar, bio, role, group_id,
                     status, created_at, updated_at, last_login_at
sessions             id (= sha256 of the cookie token), user_id, created_at,
                     expires_at, last_seen_at, ip, user_agent
groups               id, name*, description, is_default, allow_all_models,
                     sort_order, created_at, updated_at
group_models         group_id, model_id                       (composite PK)
quota_policies       id, scope ('global'|'group'|'user'), scope_id,
                     rpm, tpm,
                     window_5h_enabled, window_5h_requests,
                       window_5h_tokens, window_5h_credits,
                     window_1w_… , window_1m_… ,
                     updated_at                                UNIQUE(scope, scope_id)
providers            id, name, kind ('openai'|'anthropic'), base_url,
                     api_key_enc (BLOB), api_key_hint, headers_json,
                     anthropic_version, reasoning_style, timeout_seconds,
                     enabled, sort_order, created_at, updated_at
models               id, provider_id→providers, model_id, display_name,
                     description, avatar, enabled, sort_order,
                     supports_reasoning, supports_images, supports_vision,
                     supports_streaming, supports_system_prompt, supports_tools,
                     context_window, max_output_tokens,
                     request_weight, input_token_weight,
                     output_token_weight, reasoning_token_weight,
                     created_at, updated_at        UNIQUE(provider_id, model_id)
conversations        id, user_id, title, model_id, pinned,
                     created_at, updated_at, deleted_at
messages             id, conversation_id, user_id, seq, role, content,
                     reasoning, error, error_code, model_id, model_name,
                     provider_id, stats_json, created_at
                     UNIQUE(conversation_id, seq)
attachments          id, user_id, message_id, kind, mime, width, height,
                     size, data (BLOB), created_at
usage_records        id, user_id, group_id, provider_id, model_id, model_ref,
                     conversation_id, message_id, request_id*,
                     input_tokens, output_tokens, reasoning_tokens,
                     total_tokens, credits, status, error_code,
                     started_at, finished_at, duration_ms
usage_counters       scope_key, window_kind, window_start,
                     requests, tokens, credits     PK(scope_key, window_kind, window_start)
settings             key, value, updated_at
user_preferences     user_id, data (JSON TEXT), updated_at
```

`*` = unique index.

Indexes that matter: `usage_records(user_id, started_at)`,
`usage_records(model_id, started_at)`, `messages(conversation_id, seq)`,
`conversations(user_id, updated_at DESC)`, `sessions(expires_at)`.

### Notes on specific choices

- **`username_lower` / `email_lower`** rather than `CITEXT` — Postgres-only
  types would break SQLite parity.
- **Attachments as BLOB in the database.** One database is the whole
  deployment story; an object store is a second thing to run. Images are
  already downscaled client-side to under a megabyte, and the read path is a
  single ownership-checked row fetch. The store is behind a
  `BlobStore` interface, so an S3/disk backend later is one implementation,
  not a migration.
- **`supports_images` vs `supports_vision`** are both kept as requested:
  `supports_images` = the endpoint accepts image parts in the request;
  `supports_vision` = the model actually reasons over them. The composer
  enables attachments on the first; the model list badges the second.
- **`reasoning_style`** on the provider is what keeps the reasoning
  translation out of the gateway (see §6).

---

## 6. Provider adapter

One request shape in, one event stream out. The gateway never learns a
provider's name.

```go
package adapter

type ChatRequest struct {
	Model       ModelSpec   // upstream id + capabilities + limits
	System      string
	Messages    []Message   // Role + []Part{Text|Image}
	Temperature *float64
	MaxTokens   int
	Reasoning   Reasoning   // { Enabled bool; Effort "low"|"medium"|"high" }
	Stream      bool
	Extra       map[string]any
}

type Event struct {
	Type  EventType // Delta | ReasoningDelta | Usage | Done | Error
	Text  string
	Usage *Usage    // Input/Output/ReasoningTokens
	Err   error
}

type Adapter interface {
	Kind() string
	Chat(ctx context.Context, p Provider, req ChatRequest, sink func(Event) error) (Result, error)
	ListModels(ctx context.Context, p Provider) ([]RemoteModel, error)
}

var registry = map[string]Adapter{"openai": openAI{}, "anthropic": anthropic{}}
```

The gateway does `registry[provider.Kind].Chat(...)`. There is no
`if kind == "openai"` anywhere outside `internal/adapter`.

### Reasoning translation

The frontend only ever sends `{ enabled, effort }`. Each adapter turns that
into whatever its wire format wants, selected by the provider's
`reasoning_style` so a new upstream quirk is a config value, not a code
branch:

| `reasoning_style` | Emitted |
| --- | --- |
| `anthropic` | `thinking: {type: "enabled", budget_tokens: N}`, N from effort (2048 / 8192 / 24576), clamped below `max_tokens`; temperature omitted, which the API requires |
| `openai_effort` | `reasoning_effort: "low"\|"medium"\|"high"` |
| `openrouter` | `reasoning: {effort: "..."}` |
| `qwen` | `enable_thinking: true` |
| `none` | nothing; the model reasons or does not on its own |

Reasoning **output** arrives in three shapes, all normalised to
`ReasoningDelta` events: Anthropic's `thinking_delta`, the
`reasoning` / `reasoning_content` fields OpenAI-compatible servers have
settled on, and inline `<think>…</think>` at the head of the content. The
third needs a splitter that tolerates a stream stopping mid-tag — the
existing `splitThinking()` in `provider.js` already does this correctly and
is ported to Go as-is.

Reasoning and answer are stored in separate columns (`messages.reasoning`,
`messages.content`).

### What else moves from `provider.js` into Go

- Endpoint resolution from a partial base URL (`…`, `…/v1`, `…/v1/messages`).
- Base-URL validation: https only, except loopback; no embedded credentials.
- Adjacent same-role merging and leading-assistant trimming (an edited
  transcript can produce either, and both providers reject it).
- Image de-duplication across turns, so a picture attached three turns ago is
  sent once.
- Usage extraction (`input_tokens`/`output_tokens` vs
  `prompt_tokens`/`completion_tokens`, plus `x_groq.usage`).
- Error explanation: an auth failure names the provider and URL it was sent
  to; an image rejection on 400/415/422 says the model probably cannot read
  images rather than quoting the wire error.

---

## 7. Chat, streaming, cancellation

```
POST /api/chat            (SSE response)
  { conversation_id?, model_id, content, attachment_ids[],
    reasoning: {enabled, effort}, truncate_from_message_id?, web_search? }
```

1. `RequireUser` → the session's user; `status = 'disabled'` is rejected here.
2. Resolve the model **and** check the user's group may use it. The frontend's
   model list is a convenience; this check is the authority.
3. `quota.ReserveFor` — atomic, see §9. A rejection is a `429` carrying which
   window tripped and when it resets.
4. Load the transcript (`WHERE conversation_id = ? AND user_id = ?`), append
   the user message, create the conversation if this is the first turn.
5. `adapter.Chat` with `ctx` derived from `r.Context()`.
6. Frames are written to the client as they arrive and flushed immediately:
   `start`, `search`, `delta`, `reasoning`, `usage`, `done`, `error`.
7. On completion **or** cancellation: persist the assistant message, write the
   usage ledger row, settle the quota reservation.

`web_search` is a per-message choice, and the server honours it only while the
operator has enabled `chat.web_search`; otherwise the turn is refused before
the stream opens. When it is on, the server asks the configured endpoint
(Bing's HTML by default, or a SearXNG-compatible JSON endpoint) before calling
the provider and appends the titles, URLs and snippets to the system prompt
inside an explicit "untrusted reference material" frame. A search failure is
sent as `search {failed:true}` and the answer proceeds without it. The endpoint
is an administrator setting, so it may deliberately name a service on the
private network; a result URL is never fetched, which keeps a hostile page
from turning the search into an SSRF probe.

**Stopping** is the client closing the stream. That cancels `r.Context()`,
which cancels the outbound `http.Request`, which closes the upstream
connection — the provider stops generating and stops billing. No stop
endpoint, no request registry, no shared state. Step 7 runs on
`context.WithoutCancel(ctx)` so a cancelled turn still saves the partial
answer the user read and still records the tokens it cost.

SSE rather than WebSocket: the traffic is one-directional, it survives every
proxy unchanged, and cancellation is just closing the connection.

The client uses `fetch` + a `ReadableStream` reader rather than `EventSource`,
because the request is a POST. The SSE frame parser already written in
`provider.js` (including `\r\n\r\n` framing for proxies that rewrite line
endings) became `web/src/api/sse.ts`, which the chat, the terminal and the
trial share; the backoffice's model probe still reads its own stream.

Timeouts: `ResponseHeaderTimeout` on the upstream client, plus a per-provider
overall deadline. `WriteTimeout` on our own server is disabled for the SSE
route and enforced per-request instead, so a long generation is not cut off.

`Emit` also arms a per-frame write deadline: a client that connects and never
reads crosses the next frame's deadline, its `Emit` returns the timeout error,
and the caller cancels the turn through the same path as Stop. A client that
consumes each token as it lands never trips it, because the deadline is
re-armed on every frame — only the stuck are cut loose.

---

## 8. Usage ledger

One row per AI request, written once, never updated after settlement:

```
user_id, group_id, provider_id, model_id, model_ref, conversation_id,
message_id, request_id, input_tokens, output_tokens, reasoning_tokens,
total_tokens, credits, status, error_code, started_at, finished_at, duration_ms
```

`status` ∈ `ok | error | aborted | rejected`. An aborted turn is recorded
with the tokens it actually consumed; a quota rejection is recorded with
zeros, which is what makes "why did my request fail" answerable later.

Credits:

```
credits = request_weight
        + input_tokens     × input_token_weight     / 1000
        + output_tokens    × output_token_weight    / 1000
        + reasoning_tokens × reasoning_token_weight / 1000
```

Weights live on the model row, so a 0.2× model and a 3× model share one user
allowance. The first release can leave every weight at 1 and nothing about
the schema or the query path has to change to start using them.

Every aggregate the admin UI shows — per user, per model, per provider, per
window — is a `GROUP BY` over this table. There is no denormalised
`used_tokens` column anywhere to drift out of sync.

---

## 9. Quota

### Policy resolution

```
global default  →  user's group  →  user override      (last non-NULL wins)
```

Every field is nullable at each level; `NULL` means inherit. `*_enabled = 0`
at any level means that window is off for this user. Admins bypass
enforcement by default (a setting).

Allowance windows normally start when an account registers, so a new account
gets a complete first period. A global quota reset becomes the new anchor for
every account that already exists: immediately after one, the interface shows
five hours and seven days remaining rather than the remainder of each user's
old period. Accounts registered later start from their own registration time.

### Atomicity

The forbidden shape is `read → check → increment`. Instead, a **reservation**
is a single atomic upsert per window:

```sql
INSERT INTO usage_counters (scope_key, window_kind, window_start, requests, tokens, credits)
VALUES (?, ?, ?, 1, 0, 0)
ON CONFLICT (scope_key, window_kind, window_start)
DO UPDATE SET requests = usage_counters.requests + 1
RETURNING requests, tokens, credits;
```

The returned value is post-increment, so the check happens *after* the write:
if it is over the limit, the request is rejected and the increment is undone
in the same transaction. Two concurrent requests cannot both see room that
only one of them has. RPM/TPM use the same table with a 60-second bucket.

Settlement after the response adds the real token and credit totals to the
same rows.

This works identically on SQLite (`ON CONFLICT … DO UPDATE … RETURNING`, 3.35+)
and Postgres. `usage_counters` is a cache, not a source of truth: it can be
rebuilt from `usage_records` at any time, and stale buckets are dropped by the
janitor.

Redis is not in this design. It would be introduced only if measurement shows
the counter table is a bottleneck, which for a self-hosted server on a VPS it
will not be.

---

## 10. Security

| Concern | Handling |
| --- | --- |
| Passwords | Argon2id, `m=19MiB, t=2, p=1` (OWASP floor), with a concurrency semaphore so a login burst cannot spike memory. Tunable in config. |
| Sessions | 32 random bytes in an `HttpOnly; Secure; SameSite=Lax; Path=/` cookie. The database stores only its SHA-256, so a database leak is not a session leak. Rotated on login, revoked on logout and on disable. |
| CSRF | `SameSite=Lax` plus an `Origin` / `Sec-Fetch-Site` check on every unsafe method. No token table. |
| IDOR | Ownership is a `WHERE user_id = ?` clause on the query, never a check on the result. Conversations, messages, attachments and usage rows all follow this. |
| Authorization | Every admin route sits behind `RequireAdmin`. Model permission is checked in the gateway, not inferred from what the client asked for. |
| XSS | The markdown renderer builds elements and never produces an HTML string. Plus a strict CSP (`default-src 'self'`, no inline script). |
| SQL injection | `database/sql` placeholders only; a `rebind` helper converts `?` to `$N` for Postgres. No string-concatenated SQL anywhere. |
| Provider keys | AES-256-GCM at rest, key derived by HKDF from `OBSIDIAN_SECRET_KEY`. Never serialised into any response — the admin UI sees `••••1234`. Never logged. |
| Log redaction | A `redact()` helper for anything key-shaped; request bodies are never logged. |
| Input validation | Every handler decodes into a typed struct with explicit bounds; `MaxBytesReader` on all bodies. |
| Rate limiting | Per-IP on `/api/auth/*` (in-memory token bucket), per-user via quota everywhere else. The login, second-step, current-password and invite-code guess budgets are held in each process's memory, so N processes sharing one database give each budget N times its size; the instance-wide sign-up limit is counted in the database. The trial's per-address and instance-wide hourly budgets are in process memory for the same reason, so the trial runs on one instance. |
| Abuse review | Sign-up review produces `allow`, timed `restrict`, or `refuse`; restrictions gate all programmatic API keys at the account level. Browser chat bursts use a database-backed per-account counter and an on-demand Turnstile challenge. |
| Security audit | Access decisions are persisted in `security_events`, separately from the ordinary HTTP request log. |

Explicitly out of scope for the browser: provider API keys never reach the
HTML, the JS bundle, any network response, or `localStorage`.

---

## 11. Frontend

Vue 3 with `<script setup>`, SCSS, built by Vite, output embedded into the Go
binary via `embed.FS` and served with an SPA fallback.

```
web/src/
  main.ts          boot: dictionary + session, then mount
  router/          the table, and the guards that decide what is drawn
  api/             typed fetch client, SSE reader, error normalisation
  stores/          session.ts — who is signed in, as refs
  composables/     i18n, theme, panel host, turnstile, confetti, stored widths
  components/      Oa* — panel, select, menu, table, fields, chart, scroll area
  layouts/         AppShell, ChatLayout, AccountMenu
  icons/           the glyph set, on lucide's factory
  lib/             pure helpers: formats, chart geometry, list placement, sanitiser
  theme/           color-utils.ts, theme.ts (light/dark/auto), accent, wallpaper
  chat/            the surface, its store, markdown.ts, math.ts, image.ts
  announce/        the bell, the sheet, the two banners
  views/           one screen each, admin/ under it
  styles/          _chat, _workspace, _app, _surfaces, _base — carried over
```

The `components/` primitives are the interface's whole vocabulary: the
backoffice is built from the same panel, table, fields and select the chat and
the settings screen use, so it reads as one product rather than a dashboard
bolted to the side of one.

The stylesheets arrived as the previous build's, byte for byte, renamed to
`.scss` partials. That was deliberate — the port was meant to be
pixel-for-pixel identical to what it replaced, and re-indenting five thousand
declarations into nested Sass is a change with thousands of chances to move
something by a pixel and no way to see that it did. What has changed since is
a short list of deliberate rules, each with its reason beside it.

### Route map

```
/                 chat (redirects to /login when unauthenticated)
/login /register  auth
/settings         user settings (drawer on desktop, page on mobile)
/admin            dashboard
/admin/users      /admin/groups   /admin/providers
/admin/models     /admin/usage    /admin/settings
```

### API surface

```
POST   /api/auth/register           POST /api/auth/login
POST   /api/auth/logout             GET  /api/auth/me
GET    /api/models                  → only what this user may actually use
GET    /api/conversations           DELETE /api/conversations
GET    /api/conversations/{id}      PATCH /api/conversations/{id}   (title, pin, archive)
DELETE /api/conversations/{id}
GET    /api/projects                POST /api/projects
GET    /api/projects/{id}           PATCH /api/projects/{id}
DELETE /api/projects/{id}
POST   /api/chat                    → SSE
POST   /api/attachments             GET  /api/attachments/{id}
POST   /api/images/generate
GET    /api/usage/me                → current windows, limits, resets_at
GET    /api/uptime                  → system & model availability
GET    /api/announcements           POST /api/announcements/read  {ids}
GET    /api/announcements/{id}
GET    /api/preferences             PATCH /api/preferences
PATCH  /api/profile
GET/POST/PATCH/DELETE /api/admin/{users,groups,providers,models}/…
POST   /api/admin/providers/{id}/detect
GET    /api/admin/usage             GET/PUT /api/admin/settings
```

---

## 12. Deployment

Three supported shapes, in order of how the project expects to be run:

**1. A binary.**

```
./obsidian-arc
```

Defaults to SQLite at `./data/obsidian.db` on `:8080`, runs migrations,
creates the first admin from `OBSIDIAN_ADMIN_USER` / `OBSIDIAN_ADMIN_PASSWORD`
on an empty database, and serves the embedded SPA. Nothing else to install,
and nothing required in the environment: a missing `OBSIDIAN_SECRET_KEY` is
generated once into `./data/secret.key` and reused, with a warning saying to
set it explicitly before running a second instance against the same
database.

**2. Docker.** Multi-stage: `node` builds the SPA, `golang` builds the binary
with the SPA embedded, `scratch`/`distroless` runs it. Target image well
under 40 MB.

**3. Docker Compose.** The binary plus a Postgres service, for anyone who
wants it.

Configuration is environment variables with flag overrides, all in
`internal/config`:

```
OBSIDIAN_ADDR              :8080
OBSIDIAN_DB_DRIVER         sqlite | postgres
OBSIDIAN_DB_DSN            ./data/obsidian.db  |  postgres://…
OBSIDIAN_SECRET_KEY        encrypts provider keys; generated into the data
                           directory when unset
OBSIDIAN_SESSION_TTL       720h
OBSIDIAN_TRUST_PROXY       false
OBSIDIAN_TRUST_CLOUDFLARE   false
OBSIDIAN_LOG_LEVEL         info
```

No Kubernetes assumptions. No init containers, no sidecars, no service mesh.

---

## 13. Implementation phases

Each phase ends with `go build`, `go vet`, `go test ./...`, `tsc --noEmit`,
a frontend build, and a boot of the server before the next one starts.

| Phase | Contents |
| --- | --- |
| 1 | Repo layout, `config`, `database` (both drivers), migration runner, `httpx` middleware, embedded SPA serving, Vite/TS scaffold with the existing CSS ported, `main.go` that boots and serves |
| 2 | `auth` (argon2id, sessions, CSRF), `user`, `group`, RBAC middleware, login/register pages, first-admin bootstrap |
| 3 | `provider` (CRUD + key encryption), `model` (CRUD + capabilities + weights), `adapter` package with both adapters and their tests, upstream model detection |
| 4 | `conversation`, `attachments`, `chat` gateway, SSE streaming, cancellation, the chat UI wired to the server — the product works end to end here |
| 5 | `usage` ledger, `quota` policy + atomic counters + enforcement, usage bar in the UI |
| 6 | `admin` module and all seven admin pages |
| 7 | User settings: profile, default model, default reasoning, theme, accent, wallpaper, preference sync |
| 8 | Security pass (CSP, rate limits, redaction, an IDOR sweep), performance pass (indexes, allocation profile, bundle size), Dockerfile, Compose, README, release build |
```

API body retention measured on 2026-11-08: 2 GB of retained UTF-8 bodies, oldest first; Linux amd64 binary 28,328,096 bytes (24,625,312 without SQLite), first paint 207.96 kB gzip / 174.74 kB brotli.

API restriction reasons measured on 2026-11-08: Linux amd64 binary 28,340,384 bytes (24,641,696 without SQLite), first paint 207.96 kB gzip / 174.75 kB brotli; admin chunk 180.86 kB JS / 15.87 kB CSS and admin Chinese 38.99 kB gzip.
