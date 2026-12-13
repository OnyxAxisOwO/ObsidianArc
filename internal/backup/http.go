package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/project"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

const (
	// An export is streamed a page of messages at a time, so its memory is
	// bounded by the page rather than by the conversation or the account. It
	// holds its slot for as long as the download takes, and a slow reader keeps
	// the slot; a reader that stops taking bytes is cut off by the write
	// deadline. An import holds a document of up to 32 MiB decoded into several
	// times that. A handful at once is a normal afternoon; a hundred accounts
	// doing it together is an out-of-memory kill for everybody else.
	maxConcurrentExports = 2
	maxConcurrentImports = 4

	// The server sets no WriteTimeout, and a socket whose reader has stopped
	// taking bytes blocks a write indefinitely. The slot is held until the body
	// is written, so each write is armed with a deadline, as httpx's SSE does
	// per frame. Chunked, so a deadline is per 64 KiB rather than per whole
	// conversation: a slow reader that is still reading keeps its slot.
	exportWriteTimeout = 30 * time.Second
	exportMaxDuration  = 10 * time.Minute
	exportWriteChunk   = 64 << 10

	// The body of an import is read while the import holds one of four slots,
	// and the server's own five-minute ReadTimeout is far too long for that. Two
	// minutes is ample for the largest document the import accepts on any
	// connection an operator would reasonably run.
	importBodyTimeout = 2 * time.Minute

	// What an import may spend writing once its body is in. Set for the largest
	// file it accepts, which is two thousand transactions, and not for a
	// request that has been abandoned.
	importWriteTimeout = 10 * time.Minute

	// Imports one account may start at once, and then one every importRefill.
	importBurst  = 5
	importRefill = 10 * time.Second
)

type Handlers struct {
	service *Service

	// Imports per account per time. Held in this process's memory for the same
	// reason as the slots below: it limits this process's work.
	importRate *httpx.TokenBucketLimiter

	// The gate every write an account makes must pass: an import writes a
	// conversation per thread, so it spends disk the same way a message or an
	// upload does. Wired to the same check as the chat, so an unconfirmed
	// address is refused here too. Nil admits everyone.
	Writable func(ctx context.Context, account user.User) error

	// What is running right now. In this process's memory and behind a mutex,
	// unlike the stored-message ceiling, because the thing being limited is
	// this process's memory: a second instance has its own heap and its own
	// allowance, and there is nothing in the database for a lock to protect.
	mu      sync.Mutex
	busy    map[string]struct{} // accounts with an import or export in flight
	exports int
	imports int
}

func NewHandlers(service *Service) *Handlers {
	return &Handlers{
		service:    service,
		busy:       map[string]struct{}{},
		importRate: httpx.NewTokenBucketLimiter(1/importRefill.Seconds(), importBurst),
	}
}

// enter claims the account's one slot and a place under the global ceiling
// for that kind of work, and returns what gives both back.
//
// One at a time per account, import and export together: a second request
// from the same account is not another person, and the first is already the
// whole of what it asked for.
func (h *Handlers) enter(w http.ResponseWriter, accountID string, running *int, limit int) (func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if _, taken := h.busy[accountID]; taken {
		w.Header().Set("Retry-After", "30")
		return nil, httpx.TooManyRequests("backup_in_progress",
			"An import or export is already running for this account. Wait for it to finish.")
	}
	if *running >= limit {
		w.Header().Set("Retry-After", "30")
		return nil, httpx.TooManyRequests("backup_busy",
			"The server is busy with other exports and imports. Try again in a minute.")
	}
	h.busy[accountID] = struct{}{}
	*running++

	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			delete(h.busy, accountID)
			*running--
		})
	}, nil
}

func (h *Handlers) Routes(mux *http.ServeMux) {
	protected := func(handler httpx.Handler) http.Handler {
		return auth.RequireUser(httpx.Wrap(handler))
	}

	mux.Handle("GET /api/account/export", protected(h.export))
	mux.Handle("POST /api/account/import", protected(h.importDocument))
}

func (h *Handlers) export(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	release, err := h.enter(w, account.ID, &h.exports, maxConcurrentExports)
	if err != nil {
		return err
	}
	// Held until the last byte is written: the conversations are read while
	// the body streams, so the slot covers the whole download.
	defer release()

	// Measured before the response starts, so a refusal or a failed read is still
	// an error response rather than a body that begins and stops. The file is
	// named only once the body is about to begin: an error response carrying an
	// attachment name would be saved to disk as the export.
	if r.URL.Query().Get("format") == "tar" {
		exportCtx, cancelExport := context.WithTimeout(r.Context(), exportMaxDuration)
		defer cancelExport()
		rc := http.NewResponseController(w)
		dw := &deadlineWriter{w: w, rc: rc, timeout: exportWriteTimeout, hardDeadline: time.Now().Add(exportMaxDuration)}
		hw := &lazyHeaderWriter{
			w: dw,
			onFirstWrite: func() {
				w.Header().Set("Content-Type", "application/x-tar")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"obsidian-arc-%s-%s.tar\"", safeName(account.Username), time.Now().Format("2006-01-02")))
			},
		}
		if err := h.service.exportParts(exportCtx, account, hw, 32); err != nil {
			return err
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return nil
	}
	stream, err := h.service.openExport(r.Context(), account)
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			// 409, as the import answers a full account: the account is what is
			// too large, and sending the same request again will not change it.
			// The limits travel as details as well as in the sentence, so a reader's
			// own wording can carry the same figures.
			return httpx.Conflict("export_too_large", fmt.Sprintf(
				"This account is too large for one export file: the server imports at most %d conversations, %d messages and %d MiB, and a larger file would be refused on the way back in. Download the segmented archive with ?format=tar.",
				MaxConversations, MaxMessagesPerImport, MaxDocumentBytes>>20)).
				WithDetails(importLimits())
		}
		return httpx.Internal(err)
	}

	// Named so a browser saving it produces something recognisable a year
	// later, rather than "export.json" among nine others.
	filename := "obsidian-arc-" + safeName(account.Username) + "-" +
		time.Now().Format("2006-01-02") + ".json"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.WriteHeader(http.StatusOK)

	// A failed write is left with its deadline in the past: the connection is
	// broken and the server closes it, so nothing more is sent on it.
	rc := http.NewResponseController(w)
	exportCtx, cancelExport := context.WithTimeout(r.Context(), exportMaxDuration)
	defer cancelExport()
	if err := stream.writeTo(exportCtx, &deadlineWriter{w: w, rc: rc, timeout: exportWriteTimeout, hardDeadline: time.Now().Add(exportMaxDuration)}); err != nil {
		return err
	}
	_ = rc.SetWriteDeadline(time.Time{})
	return nil
}

// lazyHeaderWriter sets attachment headers on the first payload byte so early
// errors before streaming begins still return a clean JSON error response.
type lazyHeaderWriter struct {
	w            io.Writer
	onFirstWrite func()
	started      bool
}

func (l *lazyHeaderWriter) Write(p []byte) (int, error) {
	if !l.started && len(p) > 0 {
		l.started = true
		l.onFirstWrite()
	}
	return l.w.Write(p)
}

// deadlineWriter arms a write deadline before each chunk it passes on. A
// writer without deadline support (a test recorder, the console's in-process
// writer) is written to unchanged: the controller reports that it cannot set
// one, and the write goes ahead.
type deadlineWriter struct {
	w            io.Writer
	rc           *http.ResponseController
	timeout      time.Duration
	hardDeadline time.Time
}

func (d *deadlineWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > exportWriteChunk {
			chunk = chunk[:exportWriteChunk]
		}
		dl := time.Now().Add(d.timeout)
		if !d.hardDeadline.IsZero() && dl.After(d.hardDeadline) {
			dl = d.hardDeadline
		}
		_ = d.rc.SetWriteDeadline(dl)
		n, err := d.w.Write(chunk)
		written += n
		if err != nil {
			return written, err
		}
		p = p[len(chunk):]
	}
	return written, nil
}

// The archive importer alternates socket reads and database transactions.
// An active network deadline during a transaction could expire even when
// all the bytes needed for the next entry are already waiting; hardDeadline
// prevents a slowloris trickle from pinning one of the global import slots.
type archiveBody struct {
	io.ReadCloser
	rc           *http.ResponseController
	hardDeadline time.Time
}

func (b *archiveBody) Read(p []byte) (int, error) {
	dl := time.Now().Add(importBodyTimeout)
	if !b.hardDeadline.IsZero() && dl.After(b.hardDeadline) {
		dl = b.hardDeadline
	}
	_ = b.rc.SetReadDeadline(dl)
	n, err := b.ReadCloser.Read(p)
	if err == nil || errors.Is(err, io.EOF) {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

func (h *Handlers) importDocument(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	// Before the slot is taken, so a refused account does not hold one of the
	// four, and before the body is read: the decode is the expensive part.
	if h.Writable != nil {
		if err := h.Writable(r.Context(), account); err != nil {
			return err
		}
	}

	// Every import reads the account's stored text, whatever it writes, so a
	// repeated one is a repeated scan of up to 512 MiB. A few at once is a
	// person clicking through a file; a steady stream is not.
	if !h.importRate.Allow(account.ID) {
		w.Header().Set("Retry-After", strconv.Itoa(int(importRefill/time.Second)))
		return httpx.TooManyRequests("import_rate_limited",
			"Too many imports in a short time. Wait a few seconds and try again.")
	}

	release, err := h.enter(w, account.ID, &h.imports, maxConcurrentImports)
	if err != nil {
		return err
	}
	defer release()

	rc := http.NewResponseController(w)
	archive := r.Header.Get("Content-Type") == "application/x-tar"
	if archive {
		// After the handler, net/http may drain remaining bytes directly to
		// reuse the connection. That read also needs an idle deadline.
		defer func() { _ = rc.SetReadDeadline(time.Now().Add(importBodyTimeout)) }()
		r.Body = &archiveBody{ReadCloser: r.Body, rc: rc, hardDeadline: time.Now().Add(importWriteTimeout)}
	} else {
		_ = rc.SetReadDeadline(time.Now().Add(importBodyTimeout))
	}

	// Lenient: an export from a later release carries fields this build has
	// not heard of, and losing them is the right outcome — refusing the whole
	// file is not.
	var document Document
	if !archive {
		if err := httpx.DecodeJSONLenient(w, r, &document, MaxDocumentBytes); err != nil {
			return err
		}
	}

	// An import is a save, and each conversation in it commits on its own.
	// Stopping it when the browser goes away would leave the file part way in,
	// with nobody left to be told where it stopped. Finishing it keeps the file
	// whole; the deadline stops a database that has stopped answering from
	// holding one of the four slots for ever.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), importWriteTimeout)
	defer cancel()
	var result Result
	if archive {
		// UTF-8 and JSON escapes can expand a stored character by up to twelve bytes.
		// Allow the per-entry TAR overhead too, while bounding a malformed upload.
		body := http.MaxBytesReader(w, r.Body, 12*MaxStoredChars+2048*MaxStoredMessages)
		result, err = h.service.importParts(ctx, account, body)
	} else {
		result, err = h.service.Import(ctx, account, document)
	}
	if err != nil {
		switch {
		// Codes rather than sentences: a sentence written here is English on a
		// Chinese screen, and the reader's wording is picked by the code.
		case errors.Is(err, project.ErrTooMany):
			return httpx.Conflict("too_many_projects", "This account has reached its project limit.")
		case errors.Is(err, project.ErrNameRequired), errors.Is(err, project.ErrNameTooLong), errors.Is(err, project.ErrInstructionsLong), errors.Is(err, ErrWrongFormat):
			return httpx.BadRequestCode("import_wrong_format", "That file is not a complete Obsidian Arc export.").WithDetails(importCounts(result))
		case errors.Is(err, ErrTooLarge):
			return httpx.BadRequestCode("import_too_large",
				"That export is larger than this server will import: at most %d conversations and %d messages.",
				MaxConversations, MaxMessagesPerImport).WithDetails(importLimits())
		case errors.Is(err, ErrNULCharacter):
			return httpx.BadRequestCode("import_nul_character",
				"That export contains a NUL character (U+0000), which this server does not store.")
		case errors.Is(err, user.ErrPreferencesTooLarge):
			// Nothing has been written when the preferences are merged first, so
			// the message can say so. 409 for the same reason as storage_full: the
			// file is fine, and it will only fit once the account's own preferences
			// have shrunk.
			return httpx.Conflict("preferences_too_large",
				"This account's saved preferences are too large to take this file's preferences as well. Nothing was imported.")
		case errors.Is(err, ErrStorageFull):
			// 409 rather than 400: the document is fine and sending it again
			// will not help. Something has to be deleted first.
			//
			// The counts travel with it because the ceiling is no longer only
			// checked before anything is written — a concurrent writer can
			// fill the account between the first check and a later
			// conversation's transaction. A reader told plainly that nothing
			// was imported would re-send a file that is already partly in,
			// and get a second copy of whatever did land.
			return httpx.Conflict("storage_full",
				"This account is already storing as many messages as it may. Delete some conversations and try again.").
				WithDetails(importCounts(result))
		}
		// Any other failure can come after conversations have committed, a
		// database error at the thousandth of two thousand among them, so it
		// answers with the same counts as the storage case does. The status
		// stays a 500: the cause is not the client's to fix.
		return httpx.Internal(err).WithDetails(importCounts(result))
	}
	return httpx.WriteJSON(w, http.StatusOK, result)
}

// importLimits is the size an export or import may reach, as the answer's
// details, so a reader's sentence can quote the figures without parsing them out
// of the English one.
func importLimits() map[string]any {
	return map[string]any{
		"conversations": MaxConversations,
		"messages":      MaxMessagesPerImport,
		"mib":           MaxDocumentBytes >> 20,
	}
}

// importCounts is what an import wrote before it stopped, in the answer a
// failure carries. A reader told plainly that nothing was imported would send
// the same file again and get a second copy of whatever did land.
func importCounts(result Result) map[string]any {
	return map[string]any{
		"conversations": result.Conversations,
		"messages":      result.Messages,
		"skipped":       result.Skipped,
		"preferences":   result.Preferences,
	}
}

// safeName keeps a username usable as a filename on every platform without
// pulling in a dependency for it.
func safeName(username string) string {
	var out strings.Builder
	for _, r := range username {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			out.WriteRune(r)
		default:
			out.WriteByte('-')
		}
	}
	name := strings.Trim(out.String(), "-")
	if name == "" {
		return "account"
	}
	return name
}
