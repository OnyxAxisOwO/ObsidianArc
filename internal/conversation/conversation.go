// Package conversation owns the transcript: conversations, their messages,
// and the images attached to them.
//
// Every read and every write is scoped by the owning user in its WHERE
// clause. That is the shape rather than a convention — a method that takes a
// conversation id without a user id does not exist here, so an insecure
// direct object reference cannot be written by forgetting a check.
package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/text"
)

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

type Conversation struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	ModelID string `json:"model_id"`
	// Always ModeChat now. The column stays because rows from the work
	// surface still carry "work" in it, and those read back as chat.
	Mode Mode `json:"mode"`
	// The project it was started in, empty for the great majority that were
	// not started in one.
	ProjectID    string `json:"project_id"`
	Pinned       bool   `json:"pinned"`
	Archived     bool   `json:"archived"`
	MessageCount int    `json:"message_count"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

// Mode is the surface a conversation belongs to. Only chat is left; the type
// and the Conversation field stay so the JSON shape does not change under
// tabs built against it.
type Mode string

const ModeChat Mode = "chat"

// Valid reports whether m is a mode this build knows. An unknown one reads
// as chat rather than failing, which is also what turns an old "work" row
// into an ordinary thread.
func (m Mode) Valid() bool { return m == ModeChat }

// Stats is what the turn cost and how fast it was, shown under the answer.
// Every field is optional because plenty of endpoints report no token counts
// at all.
type Stats struct {
	MS              int64    `json:"ms"`
	FirstTokenMS    *int64   `json:"first_token_ms,omitempty"`
	Streamed        bool     `json:"streamed"`
	InputTokens     *int     `json:"input_tokens,omitempty"`
	OutputTokens    *int     `json:"output_tokens,omitempty"`
	ReasoningTokens *int     `json:"reasoning_tokens,omitempty"`
	TPS             *float64 `json:"tps,omitempty"`
	// The provider said nothing about usage and the counts were estimated
	// from the text, so the line under the answer can say "about".
	Estimated bool `json:"estimated,omitempty"`
}

type Message struct {
	ID        string `json:"id"`
	Seq       int    `json:"seq"`
	Role      Role   `json:"role"`
	Content   string `json:"content"`
	Reasoning string `json:"reasoning,omitempty"`
	Error     string `json:"error,omitempty"`
	// The code the error sentence was written for. The reader's screen
	// translates the code, and the sentence is only the fallback.
	ErrorCode string `json:"error_code,omitempty"`
	ModelID   string `json:"model_id,omitempty"`
	// Names the model as it was when the message was written, so a renamed or
	// deleted model does not leave old turns unattributed.
	ModelName   string       `json:"model_name,omitempty"`
	Stats       *Stats       `json:"stats,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	CreatedAt   int64        `json:"created_at"`
}

type Attachment struct {
	ID     string `json:"id"`
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Size   int    `json:"size"`
	// The bytes are gone; only this record of them remains. The interface
	// draws a placeholder rather than a broken image.
	Discarded bool `json:"discarded,omitempty"`
}

var (
	ErrNotFound        = errors.New("conversation: not found")
	ErrMessageNotFound = errors.New("conversation: no such message")
	ErrBranchChanged   = errors.New("conversation: branch changed")
	ErrTitleTooLong    = errors.New("conversation: title must be 120 characters or fewer")
	// The project a conversation was asked to move into is not one of the
	// owner's: gone, or somebody else's.
	ErrProjectNotFound = errors.New("conversation: no such project")
)

const (
	MaxTitleChars = 120
	// The transcript is what gets re-sent on every turn, so an unbounded
	// message is an unbounded per-turn cost.
	MaxContentChars   = 32000
	MaxReasoningChars = 60000
	MaxErrorChars     = 500
	// How many conversations the rail lists.
	DefaultListLimit = 60
	MaxListLimit     = 200
)

// MessageText keeps a delivered assistant answer intact across storage and
// backup. User-authored messages retain the same limits as the composer.
func MessageText(role Role, content, reasoning string) (string, string) {
	content, reasoning = text.Clean(content), text.Clean(reasoning)
	if role == RoleAssistant {
		return content, reasoning
	}
	return text.TrimAndTruncate(content, MaxContentChars), text.TrimAndTruncate(reasoning, MaxReasoningChars)
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

const conversationColumns = `id, title, model_id, mode, project_id, pinned, archived, message_count, created_at, updated_at`

// --- conversations --------------------------------------------------------

// NewConversation is what Create is given: everything about a conversation
// that is decided when it is opened and not after.
type NewConversation struct {
	Title   string
	ModelID string
	// Empty for a conversation that belongs to no project.
	ProjectID string
}

func (s *Store) Create(ctx context.Context, q database.Queryer, userID string, in NewConversation) (Conversation, error) {
	if q == nil {
		q = s.db
	}
	now := time.Now().UnixMilli()
	record := Conversation{
		ID:        id.New(),
		Title:     text.TrimAndTruncate(text.Clean(in.Title), MaxTitleChars),
		ModelID:   in.ModelID,
		Mode:      ModeChat,
		ProjectID: in.ProjectID,
		CreatedAt: now,
		UpdatedAt: now,
	}

	_, err := q.Exec(ctx,
		`INSERT INTO conversations (id, user_id, title, model_id, mode, project_id, pinned, archived, message_count, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, false, 0, ?, ?)`,
		record.ID, userID, record.Title, nullable(record.ModelID), string(record.Mode),
		nullable(record.ProjectID), false, record.CreatedAt, record.UpdatedAt)
	if err != nil {
		return Conversation{}, fmt.Errorf("conversation: create: %w", err)
	}
	return record, nil
}

// ListFilter narrows which conversations are listed.
type ListFilter struct {
	Limit     int
	Offset    int
	Archived  *bool
	ProjectID *string
}

// clampLimit is the page bound every list path applies. The limit can arrive
// from a query string, and without a ceiling one request reads and serialises
// every row the account holds.
func clampLimit(limit int) int {
	if limit <= 0 || limit > MaxListLimit {
		return DefaultListLimit
	}
	return limit
}

// scanConversations reads every row of a conversation query. The caller owns
// rows and closes it.
func scanConversations(rows *sql.Rows) ([]Conversation, error) {
	out := []Conversation{}
	for rows.Next() {
		record, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

// ListWithFilter returns conversations matching the given filter. Every
// paginated and unpaginated list is built here, so a new filter lands once.
func (s *Store) ListWithFilter(ctx context.Context, userID string, filter ListFilter) ([]Conversation, error) {
	limit := clampLimit(filter.Limit)
	offset := max(0, filter.Offset)

	where := []string{"user_id = ?"}
	args := []any{userID}

	if filter.Archived != nil {
		where = append(where, "archived = ?")
		args = append(args, *filter.Archived)
	}
	if filter.ProjectID != nil {
		if *filter.ProjectID == "" {
			where = append(where, "(project_id IS NULL OR project_id = '')")
		} else {
			where = append(where, "project_id = ?")
			args = append(args, *filter.ProjectID)
		}
	}

	args = append(args, limit, offset)
	rows, err := s.db.Query(ctx,
		`SELECT `+conversationColumns+` FROM conversations
		 WHERE `+strings.Join(where, " AND ")+`
		 ORDER BY pinned DESC, updated_at DESC, id DESC LIMIT ? OFFSET ?`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("conversation: list: %w", err)
	}
	defer rows.Close()
	return scanConversations(rows)
}

// ListForExport is one page of every conversation a user owns, archived ones
// included, after afterID ("" for the first page), in ID order.
//
// An export reads the account a page at a time while the account is still in
// use, so the page is keyed on the ID and not an offset. An ID never changes.
// A turn bumps updated_at and a pin reorders the rail, and either would move a
// conversation across an offset boundary, so the export would skip one or
// repeat another. ULIDs sort in creation order, so the file comes out oldest
// first.
func (s *Store) ListForExport(ctx context.Context, userID, afterID string, limit int) ([]Conversation, error) {
	// No ceiling, unlike the list paths: the caller is the backup, which picks
	// its own page size and never passes a request's number through.
	if limit <= 0 {
		limit = MaxListLimit
	}
	rows, err := s.db.Query(ctx,
		`SELECT `+conversationColumns+` FROM conversations
		 WHERE user_id = ? AND id > ?
		 ORDER BY id LIMIT ?`,
		userID, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("conversation: list for export: %w", err)
	}
	defer rows.Close()
	return scanConversations(rows)
}

func (s *Store) Get(ctx context.Context, q database.Queryer, userID, conversationID string) (Conversation, error) {
	if q == nil {
		q = s.db
	}
	return scanConversation(q.QueryRow(ctx,
		`SELECT `+conversationColumns+` FROM conversations WHERE id = ? AND user_id = ?`,
		conversationID, userID))
}

type Update struct {
	Title    *string
	Pinned   *bool
	Archived *bool
	// Moves it into a project, or out of every project when empty.
	ProjectID *string
}

func (s *Store) Update(ctx context.Context, userID, conversationID string, in Update) (Conversation, error) {
	sets := []string{}
	args := []any{}

	if in.Title != nil {
		title := strings.TrimSpace(text.Clean(*in.Title))
		if utf8.RuneCountInString(title) > MaxTitleChars {
			return Conversation{}, ErrTitleTooLong
		}
		sets = append(sets, "title = ?")
		args = append(args, title)
	}
	if in.Pinned != nil {
		sets = append(sets, "pinned = ?")
		args = append(args, *in.Pinned)
	}
	if in.Archived != nil {
		sets = append(sets, "archived = ?")
		args = append(args, *in.Archived)
	}
	// The owner's project or none. Checked in the statement itself rather than
	// read first: a project deleted, or never this person's, between a check
	// and the write would otherwise become a foreign-key error, or worse a
	// conversation filed under somebody else's project.
	where := "id = ? AND user_id = ?"
	var whereArgs []any
	if in.ProjectID != nil {
		if *in.ProjectID == "" {
			sets = append(sets, "project_id = NULL")
		} else {
			sets = append(sets, "project_id = ?")
			args = append(args, *in.ProjectID)
			where += " AND EXISTS (SELECT 1 FROM projects WHERE id = ? AND user_id = ?)"
			whereArgs = append(whereArgs, *in.ProjectID, userID)
		}
	}
	if len(sets) == 0 {
		return s.Get(ctx, nil, userID, conversationID)
	}

	// updated_at is deliberately not touched: renaming a conversation, or
	// filing it, should not reorder the rail.
	args = append(args, conversationID, userID)
	args = append(args, whereArgs...)
	result, err := s.db.Exec(ctx,
		`UPDATE conversations SET `+strings.Join(sets, ", ")+` WHERE `+where, args...)
	if err != nil {
		return Conversation{}, fmt.Errorf("conversation: update: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Conversation{}, fmt.Errorf("conversation: update rows: %w", err)
	}
	if affected == 0 {
		// Which of the two conditions failed decides the answer: a missing
		// conversation and a missing project are different mistakes.
		if in.ProjectID != nil && *in.ProjectID != "" {
			if _, err := s.Get(ctx, nil, userID, conversationID); err == nil {
				return Conversation{}, ErrProjectNotFound
			}
		}
		return Conversation{}, ErrNotFound
	}
	return s.Get(ctx, nil, userID, conversationID)
}

func (s *Store) Delete(ctx context.Context, userID, conversationID string) error {
	result, err := s.db.Exec(ctx, `DELETE FROM conversations WHERE id = ? AND user_id = ?`,
		conversationID, userID)
	if err != nil {
		return fmt.Errorf("conversation: delete: %w", err)
	}
	// A driver that cannot report the count must not look like a missing row:
	// that would answer 404 for a delete that may well have happened.
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("conversation: delete rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteAll(ctx context.Context, userID string) (int64, error) {
	result, err := s.db.Exec(ctx, `DELETE FROM conversations WHERE user_id = ?`, userID)
	if err != nil {
		return 0, fmt.Errorf("conversation: delete all: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("conversation: delete all rows: %w", err)
	}
	return removed, nil
}

// --- messages --------------------------------------------------------------

const messageColumns = `m.id, m.seq, m.role, m.content, m.reasoning, m.error, m.error_code,
	m.model_id, m.model_name, m.stats_json, m.created_at`

// requestColumns is what a provider request is built from. The reasoning a
// model showed is never sent back to it, and it runs to tens of kilobytes a
// message: reading it for the forty messages a turn replays cost megabytes of
// reads and decompression per turn, all of it dropped.
const requestColumns = `m.id, m.seq, m.role, m.content, m.created_at`

// Messages returns a conversation's transcript in order, with attachments
// attached. Two queries rather than a join with fan-out, so a conversation
// with many images does not multiply every message row by its pictures.
func (s *Store) Messages(ctx context.Context, q database.Queryer, userID, conversationID string) ([]Message, error) {
	if q == nil {
		q = s.db
	}
	rows, err := q.Query(ctx,
		`SELECT `+messageColumns+`
		 FROM messages m
		 WHERE m.conversation_id = ? AND m.user_id = ?
		 ORDER BY m.seq`,
		conversationID, userID)
	if err != nil {
		return nil, fmt.Errorf("conversation: messages: %w", err)
	}
	defer rows.Close()

	messages, err := scanMessages(rows)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return messages, nil
	}
	return messages, attachTo(ctx, q, userID, conversationID, messages, 0, math.MaxInt32)
}

// MessagePage returns up to limit messages of a conversation after sequence
// afterSeq, oldest first, with their attachments. It is how an export reads a
// conversation a page at a time, so the rows of a long one are never all held
// at once.
func (s *Store) MessagePage(ctx context.Context, q database.Queryer, userID, conversationID string, afterSeq, limit int) ([]Message, error) {
	if q == nil {
		q = s.db
	}
	rows, err := q.Query(ctx,
		`SELECT `+messageColumns+`
		 FROM messages m
		 WHERE m.conversation_id = ? AND m.user_id = ? AND m.seq > ?
		 ORDER BY m.seq
		 LIMIT ?`,
		conversationID, userID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("conversation: message page: %w", err)
	}
	// A single generated answer can occupy an entire provider response. Read
	// until either limit is met so a page never accumulates many such answers.
	messages := []Message{}
	size := 0
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		messages = append(messages, message)
		size += len(message.Content) + len(message.Reasoning)
		if size >= 1<<20 {
			break
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(messages) == 0 {
		return messages, err
	}
	// Seq is unique within a conversation, so the page's own range picks out
	// exactly its attachments and no others.
	return messages, attachTo(ctx, q, userID, conversationID, messages,
		messages[0].Seq, messages[len(messages)-1].Seq)
}

func scanMessages(rows *sql.Rows) ([]Message, error) {
	messages := []Message{}
	for rows.Next() {
		record, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, record)
	}
	return messages, rows.Err()
}

// attachTo fills in the attachments of messages whose seq lies in [fromSeq,
// toSeq]. The messages must be the ones the caller read in that range.
func attachTo(ctx context.Context, q database.Queryer, userID, conversationID string, messages []Message, fromSeq, toSeq int) error {
	index := make(map[string]int, len(messages))
	for position, message := range messages {
		index[message.ID] = position
	}

	attachments, err := q.Query(ctx,
		`SELECT a.id, a.message_id, a.mime, a.width, a.height, a.size, a.discarded_at
		 FROM attachments a
		 JOIN messages m ON m.id = a.message_id
		 WHERE m.conversation_id = ? AND a.user_id = ? AND m.seq BETWEEN ? AND ?
		 ORDER BY a.created_at`,
		conversationID, userID, fromSeq, toSeq)
	if err != nil {
		return fmt.Errorf("conversation: attachments: %w", err)
	}
	defer attachments.Close()

	for attachments.Next() {
		var (
			record      Attachment
			messageID   string
			discardedAt int64
		)
		if err := attachments.Scan(&record.ID, &messageID, &record.Mime,
			&record.Width, &record.Height, &record.Size, &discardedAt); err != nil {
			return fmt.Errorf("conversation: attachment scan: %w", err)
		}
		record.Discarded = discardedAt > 0
		if position, ok := index[messageID]; ok {
			messages[position].Attachments = append(messages[position].Attachments, record)
		}
	}
	return attachments.Err()
}

// ForRequest is the part of a transcript the next turn re-sends: the newest
// limit messages the model should see, oldest first, with their attachments.
//
// Failed assistant turns are left out here, in the query — replaying "I could
// not reach the API" as though the assistant had said it teaches the model
// that refusing is a valid answer shape — and so is everything older than the
// limit. Reading the whole transcript and keeping only the tail in Go would
// cost the whole history in reads, JSON decoding and memory on every turn. The
// (conversation_id, seq) unique index answers this one walking backwards from
// the newest row. A limit of zero or less
// means the whole usable transcript.
func (s *Store) ForRequest(ctx context.Context, q database.Queryer, userID, conversationID string, limit int) ([]Message, error) {
	if q == nil {
		q = s.db
	}
	query := `SELECT ` + requestColumns + `
		 FROM messages m
		 WHERE m.conversation_id = ? AND m.user_id = ?
		   AND NOT (m.role = ? AND (m.error <> '' OR m.content = ''))
		 ORDER BY m.seq DESC`
	args := []any{conversationID, userID, RoleAssistant}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("conversation: messages for request: %w", err)
	}
	defer rows.Close()

	messages := []Message{}
	for rows.Next() {
		var record Message
		if err := rows.Scan(&record.ID, &record.Seq, &record.Role, &record.Content, &record.CreatedAt); err != nil {
			return nil, fmt.Errorf("conversation: message scan: %w", err)
		}
		messages = append(messages, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Newest first off the index, oldest first for the model.
	for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
		messages[i], messages[j] = messages[j], messages[i]
	}
	if len(messages) == 0 {
		return messages, nil
	}

	// The pictures are asked for a batch of messages at a time. One placeholder
	// per message fails once a long transcript has more of them than a driver
	// takes in one statement, and the turn fails with it. A subquery with the
	// same filter would avoid the list, but it could pick a different window
	// from the messages read above if a message is appended in between, and
	// the pictures of the older ones would be lost.
	for start := 0; start < len(messages); start += requestPictureBatch {
		if err := s.requestPictures(ctx, q, userID, messages[start:min(start+requestPictureBatch, len(messages))]); err != nil {
			return nil, err
		}
	}
	return messages, nil
}

// HistoryBytes returns the total character length of usable messages that will
// precede a turn in conversationID, scoped strictly to userID and excluding
// messages at or after truncateFromMessageID when rewinding a branch.
func (s *Store) HistoryBytes(ctx context.Context, userID, conversationID, truncateFromMessageID string) (int64, error) {
	var (
		total int64
		err   error
	)
	if truncateFromMessageID != "" {
		var seq int
		err = s.db.QueryRow(ctx,
			`SELECT seq FROM messages WHERE id = ? AND conversation_id = ? AND user_id = ?`,
			truncateFromMessageID, conversationID, userID).Scan(&seq)
		if err != nil {
			if database.IsNotFound(err) {
				return 0, nil
			}
			return 0, fmt.Errorf("conversation: locate truncate point: %w", err)
		}
		err = s.db.QueryRow(ctx,
			`SELECT COALESCE(SUM(LENGTH(content)), 0) FROM messages
			 WHERE conversation_id = ? AND user_id = ? AND seq < ?
			   AND NOT (role = ? AND (error <> '' OR content = ''))`,
			conversationID, userID, seq, RoleAssistant).Scan(&total)
	} else {
		err = s.db.QueryRow(ctx,
			`SELECT COALESCE(SUM(LENGTH(content)), 0) FROM messages
			 WHERE conversation_id = ? AND user_id = ?
			   AND NOT (role = ? AND (error <> '' OR content = ''))`,
			conversationID, userID, RoleAssistant).Scan(&total)
	}
	if err != nil {
		return 0, fmt.Errorf("conversation: history bytes: %w", err)
	}
	return total, nil
}

// requestPictureBatch is how many messages one picture query names.
const requestPictureBatch = 500

// requestPictures attaches the pictures of batch to its messages, in place.
// A picture whose message is not in the batch is not in the index and is
// skipped.
func (s *Store) requestPictures(ctx context.Context, q database.Queryer, userID string, batch []Message) error {
	index := make(map[string]int, len(batch))
	ids := make([]any, 0, len(batch)+1)
	ids = append(ids, userID)
	for position, message := range batch {
		index[message.ID] = position
		ids = append(ids, message.ID)
	}
	attachments, err := q.Query(ctx,
		`SELECT a.id, a.message_id, a.mime, a.width, a.height, a.size, a.discarded_at
		 FROM attachments a
		 WHERE a.user_id = ? AND a.message_id IN (`+database.Placeholders(len(batch))+`)
		 ORDER BY a.created_at`, ids...)
	if err != nil {
		return fmt.Errorf("conversation: attachments for request: %w", err)
	}
	defer attachments.Close()
	for attachments.Next() {
		var (
			record      Attachment
			messageID   string
			discardedAt int64
		)
		if err := attachments.Scan(&record.ID, &messageID, &record.Mime,
			&record.Width, &record.Height, &record.Size, &discardedAt); err != nil {
			return fmt.Errorf("conversation: attachment scan: %w", err)
		}
		record.Discarded = discardedAt > 0
		if position, ok := index[messageID]; ok {
			batch[position].Attachments = append(batch[position].Attachments, record)
		}
	}
	return attachments.Err()
}

// AppendInput is one message to add. Seq is assigned by the store so two
// concurrent turns cannot land on the same position.
type AppendInput struct {
	// A backup supplies the original timestamp. Ordinary writes use the current time.
	CreatedAt      int64
	ConversationID string
	UserID         string
	Role           Role
	Content        string
	Reasoning      string
	Error          string
	// The stable code for Error, stored beside it so a reader's screen can
	// translate the code rather than show the stored English.
	ErrorCode string
	ModelID   string
	// The model's name at the time. Stored rather than joined, so deleting a
	// model does not unattribute every answer it ever gave.
	ModelName     string
	ProviderID    string
	Stats         *Stats
	AttachmentIDs []string
	// When set, the append is allowed only on the branch captured before generation.
	ExpectedBranch *int64
}

func (s *Store) Append(ctx context.Context, q database.Queryer, in AppendInput) (Message, error) {
	// A caller that already has a transaction passes it in and gets the same
	// lock inside that one; appendIn takes it first, before the maximum is
	// read, so the two paths cannot disagree about the order.
	if tx, ok := q.(*database.Tx); ok {
		return s.appendIn(ctx, tx, in)
	}

	// The sequence number is read and then written, so the two have to be one
	// transaction holding the conversation's row. Two turns on one
	// conversation — two tabs, or a resend while the first is still streaming
	// — otherwise read the same MAX(seq) and choose the same position, and
	// ux_messages_seq turns the loser into a unique-constraint error: the
	// reader gets a turn that failed for no reason they can act on, and
	// because the append returns before the usage is recorded, the turn never
	// reaches the ledger either. A non-transaction handle is not used directly
	// for the same reason: its lock would be committed on its own at once.
	var record Message
	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		var err error
		record, err = s.appendIn(ctx, tx, in)
		return err
	})
	if err != nil {
		return Message{}, err
	}
	return record, nil
}

// lockConversation takes the conversation's row lock for the rest of the
// transaction, before anything is read that the write depends on. A no-op update
// is the portable spelling AGENTS.md names for a row lock: it changes nothing,
// the engine does not optimise it away, and a second writer waits here. On
// PostgreSQL it is a row lock; on SQLite it is the write transaction the whole
// change runs inside.
func lockConversation(ctx context.Context, q database.Queryer, userID, conversationID string) error {
	result, err := q.Exec(ctx,
		`UPDATE conversations SET updated_at = updated_at WHERE id = ? AND user_id = ?`,
		conversationID, userID)
	if err != nil {
		return fmt.Errorf("conversation: lock: %w", err)
	}
	// The owner is in the WHERE clause, so zero rows means the conversation is
	// gone or belongs to someone else. Without this check the caller's insert
	// would still go through, filed under the caller's id in a stranger's thread.
	if affected, rowsErr := result.RowsAffected(); rowsErr == nil && affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) appendIn(ctx context.Context, q database.Queryer, in AppendInput) (Message, error) {
	// The lock, first, before the maximum below is read, so a second appender
	// waits here instead of reading the same maximum.
	if err := lockConversation(ctx, q, in.UserID, in.ConversationID); err != nil {
		return Message{}, err
	}

	if in.ExpectedBranch != nil {
		var revision int64
		if err := q.QueryRow(ctx, `SELECT branch_revision FROM conversations WHERE id = ? AND user_id = ?`, in.ConversationID, in.UserID).Scan(&revision); err != nil {
			return Message{}, err
		}
		if revision != *in.ExpectedBranch {
			return Message{}, ErrBranchChanged
		}
	}
	var next int
	// COALESCE rather than a separate "is this the first message" branch.
	err := q.QueryRow(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE conversation_id = ?`,
		in.ConversationID).Scan(&next)
	if err != nil {
		return Message{}, fmt.Errorf("conversation: next seq: %w", err)
	}

	// A NUL byte fails the whole INSERT on PostgreSQL, so it is removed before
	// the limits count the text. Every writer goes through here, and a model's
	// answer is the text no caller can refuse first.
	content, reasoning := MessageText(in.Role, in.Content, in.Reasoning)
	createdAt := in.CreatedAt
	if createdAt == 0 {
		createdAt = time.Now().UnixMilli()
	}
	record := Message{
		ID:        id.New(),
		Seq:       next,
		Role:      in.Role,
		Content:   content,
		Reasoning: reasoning,
		Error:     text.TrimAndTruncate(text.Clean(in.Error), MaxErrorChars),
		ErrorCode: in.ErrorCode,
		ModelID:   in.ModelID,
		ModelName: in.ModelName,
		Stats:     in.Stats,
		CreatedAt: createdAt,
	}

	stats := ""
	if in.Stats != nil {
		encoded, err := json.Marshal(in.Stats)
		if err != nil {
			return Message{}, fmt.Errorf("conversation: encode stats: %w", err)
		}
		stats = string(encoded)
	}

	// tool_calls_json keeps its default: nothing writes it now, and rows that a
	// removed surface wrote keep what they had.
	_, err = q.Exec(ctx,
		`INSERT INTO messages (id, conversation_id, user_id, seq, role, content, reasoning,
		 error, error_code, model_id, model_name, provider_id, stats_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID, in.ConversationID, in.UserID, record.Seq, record.Role, record.Content,
		record.Reasoning, record.Error, record.ErrorCode, nullable(in.ModelID), record.ModelName,
		nullable(in.ProviderID), stats, record.CreatedAt)
	if err != nil {
		return Message{}, fmt.Errorf("conversation: append: %w", err)
	}

	if len(in.AttachmentIDs) > 0 {
		attached, err := s.linkAttachments(ctx, q, in.UserID, record.ID, in.AttachmentIDs)
		if err != nil {
			return Message{}, err
		}
		record.Attachments = attached
	}

	if err := s.touch(ctx, q, in.ConversationID, in.UserID); err != nil {
		return Message{}, err
	}
	return record, nil
}

// TruncateFrom removes a message and everything after it. This is what makes
// editing an earlier turn and regenerating an answer the same operation: the
// replies to a question that no longer exists go with it.
func (s *Store) TruncateFrom(ctx context.Context, q database.Queryer, userID, conversationID, messageID string) error {
	// A plain handle is not used directly, for the same reason as in Append:
	// the lock below would commit on its own at once, and the position read and
	// the delete after it would run unlocked.
	if _, ok := q.(*database.Tx); !ok {
		return s.db.Tx(ctx, func(tx *database.Tx) error {
			return s.TruncateFrom(ctx, tx, userID, conversationID, messageID)
		})
	}

	// The position read below and the delete after it are a check and a write,
	// so the conversation is locked first: a turn appending at the same moment
	// must not commit a message between the two that the delete then removes
	// without the reader having chosen it.
	if err := lockConversation(ctx, q, userID, conversationID); err != nil {
		return err
	}

	var seq int
	err := q.QueryRow(ctx,
		`SELECT seq FROM messages WHERE id = ? AND conversation_id = ? AND user_id = ?`,
		messageID, conversationID, userID).Scan(&seq)
	if err != nil {
		if database.IsNotFound(err) {
			return ErrMessageNotFound
		}
		return fmt.Errorf("conversation: locate message: %w", err)
	}

	if _, err := q.Exec(ctx,
		`DELETE FROM messages WHERE conversation_id = ? AND user_id = ? AND seq >= ?`,
		conversationID, userID, seq); err != nil {
		return fmt.Errorf("conversation: truncate: %w", err)
	}
	if _, err := q.Exec(ctx, `UPDATE conversations SET branch_revision = branch_revision + 1 WHERE id = ? AND user_id = ?`, conversationID, userID); err != nil {
		return err
	}
	return s.touch(ctx, q, conversationID, userID)
}

// BranchRevision locks the conversation and captures its current branch inside
// the same transaction that opens a turn.
func (s *Store) BranchRevision(ctx context.Context, tx *database.Tx, userID, conversationID string) (int64, error) {
	if err := lockConversation(ctx, tx, userID, conversationID); err != nil {
		return 0, err
	}
	var revision int64
	err := tx.QueryRow(ctx, `SELECT branch_revision FROM conversations WHERE id = ? AND user_id = ?`, conversationID, userID).Scan(&revision)
	return revision, err
}

// Message returns a single message with its attachments.
func (s *Store) Message(ctx context.Context, q database.Queryer, userID, conversationID, messageID string) (Message, error) {
	if q == nil {
		q = s.db
	}
	record, err := scanMessage(q.QueryRow(ctx,
		`SELECT `+messageColumns+`
		 FROM messages m
		 WHERE m.id = ? AND m.conversation_id = ? AND m.user_id = ?`,
		messageID, conversationID, userID))
	if err != nil {
		return Message{}, err
	}

	rows, err := q.Query(ctx,
		`SELECT a.id, a.message_id, a.mime, a.width, a.height, a.size, a.discarded_at
		 FROM attachments a
		 WHERE a.message_id = ? AND a.user_id = ?
		 ORDER BY a.created_at`,
		messageID, userID)
	if err != nil {
		return Message{}, fmt.Errorf("conversation: message attachments: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			att         Attachment
			msgID       string
			discardedAt int64
		)
		if err := rows.Scan(&att.ID, &msgID, &att.Mime, &att.Width, &att.Height, &att.Size, &discardedAt); err != nil {
			return Message{}, fmt.Errorf("conversation: attachment scan: %w", err)
		}
		att.Discarded = discardedAt > 0
		record.Attachments = append(record.Attachments, att)
	}
	return record, rows.Err()
}

// UpdateMessage replaces the content of an existing message.
func (s *Store) UpdateMessage(ctx context.Context, q database.Queryer, userID, conversationID, messageID, content string) (Message, error) {
	if q == nil {
		var record Message
		err := s.db.Tx(ctx, func(tx *database.Tx) error {
			var err error
			record, err = s.UpdateMessage(ctx, tx, userID, conversationID, messageID, content)
			return err
		})
		return record, err
	}
	if err := lockConversation(ctx, q, userID, conversationID); err != nil {
		return Message{}, err
	}
	trimmed := text.TrimAndTruncate(text.Clean(content), MaxContentChars)
	result, err := q.Exec(ctx,
		`UPDATE messages SET content = ? WHERE id = ? AND conversation_id = ? AND user_id = ?`,
		trimmed, messageID, conversationID, userID)
	if err != nil {
		return Message{}, fmt.Errorf("conversation: update message: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Message{}, fmt.Errorf("conversation: update message rows: %w", err)
	}
	if affected == 0 {
		return Message{}, ErrMessageNotFound
	}
	if _, err := q.Exec(ctx, `UPDATE conversations SET branch_revision = branch_revision + 1 WHERE id = ? AND user_id = ?`, conversationID, userID); err != nil {
		return Message{}, err
	}
	if err := s.touch(ctx, q, conversationID, userID); err != nil {
		return Message{}, err
	}
	return s.Message(ctx, q, userID, conversationID, messageID)
}

// touch keeps message_count and updated_at correct after any change. Counting
// rather than incrementing, because a truncate removes an unknown number.
func (s *Store) touch(ctx context.Context, q database.Queryer, conversationID, userID string) error {
	_, err := q.Exec(ctx,
		`UPDATE conversations
		 SET updated_at = ?,
		     message_count = (SELECT COUNT(*) FROM messages WHERE conversation_id = ?)
		 WHERE id = ? AND user_id = ?`,
		time.Now().UnixMilli(), conversationID, conversationID, userID)
	if err != nil {
		return fmt.Errorf("conversation: touch: %w", err)
	}
	return nil
}

// SetModel records which model a conversation last used.
func (s *Store) SetModel(ctx context.Context, q database.Queryer, userID, conversationID, modelID string) error {
	if q == nil {
		q = s.db
	}
	_, err := q.Exec(ctx, `UPDATE conversations SET model_id = ? WHERE id = ? AND user_id = ?`,
		nullable(modelID), conversationID, userID)
	if err != nil {
		return fmt.Errorf("conversation: set model: %w", err)
	}
	return nil
}

// SetTitle is used once per conversation, when the first turn names it.
func (s *Store) SetTitle(ctx context.Context, q database.Queryer, userID, conversationID, title string) error {
	if q == nil {
		q = s.db
	}
	_, err := q.Exec(ctx, `UPDATE conversations SET title = ? WHERE id = ? AND user_id = ? AND title = ''`,
		text.TrimAndTruncate(text.Clean(title), MaxTitleChars), conversationID, userID)
	if err != nil {
		return fmt.Errorf("conversation: set title: %w", err)
	}
	return nil
}

// DeriveTitle names a conversation by its opening line, which is what a user
// recognises it by. Stored rather than derived on read, so a rename sticks.
func DeriveTitle(content string) string {
	// Only the opening can reach the title, and splitting the whole message
	// into words would allocate for every one of them. The scan walks the
	// message once and stops as soon as it has sixty-one characters of
	// collapsed text, one more than the title keeps, so the cut lands in text
	// that runs on past it, as it would for the whole message. It does not stop
	// after a fixed number of bytes: whitespace it drops does not count, so a
	// message that opens with a long run of newlines still gets its title from
	// the words after the run.
	var b strings.Builder
	pending, runes := false, 0
	for i := 0; i < len(content) && runes <= 60; {
		r, size := utf8.DecodeRuneInString(content[i:])
		i += size
		if unicode.IsSpace(r) {
			pending = b.Len() > 0
			continue
		}
		if pending {
			b.WriteByte(' ')
			pending = false
			runes++
		}
		b.WriteString(content[i-size : i])
		runes++
	}
	return text.TrimAndTruncate(b.String(), 60)
}

// --- scanning ---------------------------------------------------------------

type rowScanner = database.RowScanner

func scanConversation(row rowScanner) (Conversation, error) {
	var (
		record    Conversation
		modelID   sql.NullString
		mode      string
		projectID sql.NullString
	)
	err := row.Scan(&record.ID, &record.Title, &modelID, &mode, &projectID, &record.Pinned,
		&record.Archived, &record.MessageCount, &record.CreatedAt, &record.UpdatedAt)
	if err != nil {
		if database.IsNotFound(err) {
			return Conversation{}, ErrNotFound
		}
		return Conversation{}, fmt.Errorf("conversation: scan: %w", err)
	}
	record.ModelID = modelID.String
	record.ProjectID = projectID.String
	// An unrecognised mode reads as chat rather than as itself: a row a
	// newer build wrote should not stop an older one opening the thread.
	if record.Mode = Mode(mode); !record.Mode.Valid() {
		record.Mode = ModeChat
	}
	return record, nil
}

func scanMessage(row rowScanner) (Message, error) {
	var (
		record  Message
		modelID sql.NullString
		stats   string
	)
	err := row.Scan(&record.ID, &record.Seq, &record.Role, &record.Content, &record.Reasoning,
		&record.Error, &record.ErrorCode, &modelID, &record.ModelName, &stats, &record.CreatedAt)
	if err != nil {
		if database.IsNotFound(err) {
			return Message{}, ErrMessageNotFound
		}
		return Message{}, fmt.Errorf("conversation: message scan: %w", err)
	}
	record.ModelID = modelID.String
	if stats != "" {
		var decoded Stats
		if err := json.Unmarshal([]byte(stats), &decoded); err != nil {
			slog.Warn("message stats do not decode; the answer shows without them", "message", record.ID, "error", err)
		} else {
			record.Stats = &decoded
		}
	}
	return record, nil
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// CountMessages is how many messages one account is storing.
//
// user_id is denormalised onto the row precisely so a question like this is
// one indexed count rather than a join through every conversation.
func (s *Store) CountMessages(ctx context.Context, q database.Queryer, userID string) (int, error) {
	if q == nil {
		q = s.db
	}
	var count int
	err := q.QueryRow(ctx,
		`SELECT COUNT(*) FROM messages WHERE user_id = ?`, userID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("conversation: count messages: %w", err)
	}
	return count, nil
}
