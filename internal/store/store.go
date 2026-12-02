package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type Status int

const (
	StatusPending Status = iota
	StatusSent
	StatusDelivered
	StatusRead
	StatusFailed
)

var MutedForever = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

type Chat struct {
	JID         string
	Name        string
	LastTS      time.Time
	LastText    string
	LastDeleted bool
	Unread      int
	UnreadForMe int // unread messages that @mention you or reply to you (groups)
	Pinned      bool
	Archived    bool
	MutedUntil  time.Time
	IsGroup     bool
}

func (c Chat) Muted() bool {
	return c.MutedUntil.After(time.Now())
}

type Message struct {
	ChatJID     string
	ID          string
	SenderJID   string
	SenderName  string
	FromMe      bool
	TS          time.Time
	Text        string
	Status      Status
	Read        bool
	Edited      bool
	Deleted     bool
	MediaType   string
	Media       []byte
	QuoteID     string
	QuoteSender string
	QuoteText   string
	Forwarded   bool
	ReceivedAt  time.Time // set for live incoming messages
	Starred     bool
	Reactions   map[string]string

	// MentionsMe / RepliesMe are set on incoming messages; stored together as for_me.
	MentionsMe bool
	RepliesMe  bool
}

// ForMe is a message the chat list highlights: an @mention of you, or a reply to you in a group.
func (m Message) ForMe() bool {
	return !m.FromMe && (m.MentionsMe || (m.RepliesMe && strings.HasSuffix(m.ChatJID, "@g.us")))
}

type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS chats (
	jid         TEXT PRIMARY KEY,
	name        TEXT NOT NULL DEFAULT '',
	last_ts     INTEGER NOT NULL DEFAULT 0,
	pinned      INTEGER NOT NULL DEFAULT 0,
	archived    INTEGER NOT NULL DEFAULT 0,
	muted_until INTEGER NOT NULL DEFAULT 0,
	is_group    INTEGER NOT NULL DEFAULT 0,
	sync_unread INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS messages (
	chat_jid    TEXT NOT NULL,
	id          TEXT NOT NULL,
	sender_jid  TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	from_me     INTEGER NOT NULL DEFAULT 0,
	ts          INTEGER NOT NULL,
	text        TEXT NOT NULL DEFAULT '',
	status      INTEGER NOT NULL DEFAULT 0,
	read        INTEGER NOT NULL DEFAULT 0,
	edited      INTEGER NOT NULL DEFAULT 0,
	deleted     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (chat_jid, id)
);
CREATE INDEX IF NOT EXISTS messages_chat_ts ON messages (chat_jid, ts);
CREATE INDEX IF NOT EXISTS messages_id ON messages (id);
CREATE INDEX IF NOT EXISTS messages_unread ON messages (chat_jid) WHERE read = 0 AND from_me = 0;
`

func Open(db *sql.DB) (*Store, error) {
	if _, err := db.Exec(schema + receiptsSchema + draftsSchema + pinsSchema); err != nil {
		return nil, err
	}
	s := &Store{db: db}
	if err := s.addColumn("messages", "media_type", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return nil, err
	}
	for _, col := range [][2]string{
		{"media", "BLOB"},
		{"quote_id", "TEXT NOT NULL DEFAULT ''"},
		{"quote_sender", "TEXT NOT NULL DEFAULT ''"},
		{"quote_text", "TEXT NOT NULL DEFAULT ''"},
		{"forwarded", "INTEGER NOT NULL DEFAULT 0"},
		{"starred", "INTEGER NOT NULL DEFAULT 0"},
		{"reactions", "TEXT NOT NULL DEFAULT ''"},
		{"for_me", "INTEGER NOT NULL DEFAULT 0"},
		{"received_at", "INTEGER NOT NULL DEFAULT 0"}, // live incoming: when it reached this computer
		{"read_at", "INTEGER NOT NULL DEFAULT 0"},     // incoming: when you read it
	} {
		if err := s.addColumn("messages", col[0], col[1]); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) addColumn(table, column, def string) error {
	rows, err := s.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + def)
	return err
}

func (s *Store) EnsureChat(jid string, isGroup bool) error {
	_, err := s.db.Exec(`INSERT INTO chats (jid, is_group) VALUES (?, ?) ON CONFLICT (jid) DO NOTHING`, jid, isGroup)
	return err
}

func (s *Store) SetChatName(jid, name string) error {
	if name == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE chats SET name = ? WHERE jid = ?`, name, jid)
	return err
}

func (s *Store) SetChatNameIfEmpty(jid, name string) error {
	if name == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE chats SET name = ? WHERE jid = ? AND name = ''`, name, jid)
	return err
}

func (s *Store) SetPinned(jid string, pinned bool) error {
	_, err := s.db.Exec(`UPDATE chats SET pinned = ? WHERE jid = ?`, pinned, jid)
	return err
}

func (s *Store) SetArchived(jid string, archived bool) error {
	_, err := s.db.Exec(`UPDATE chats SET archived = ? WHERE jid = ?`, archived, jid)
	return err
}

func (s *Store) SetMutedUntil(jid string, until time.Time) error {
	_, err := s.db.Exec(`UPDATE chats SET muted_until = ? WHERE jid = ?`, until.Unix(), jid)
	return err
}

func (s *Store) SetSyncUnread(jid string, n int) error {
	_, err := s.db.Exec(`UPDATE chats SET sync_unread = ? WHERE jid = ?`, n, jid)
	return err
}

func (s *Store) TouchChat(jid string, ts time.Time) error {
	_, err := s.db.Exec(`UPDATE chats SET last_ts = MAX(last_ts, ?) WHERE jid = ?`, ts.Unix(), jid)
	return err
}

func (s *Store) PutMessage(m Message) error {
	if err := s.EnsureChat(m.ChatJID, strings.HasSuffix(m.ChatJID, "@g.us")); err != nil {
		return err
	}
	_, err := s.db.Exec(`
		INSERT INTO messages (chat_jid, id, sender_jid, sender_name, from_me, ts, text, status, read, media_type, media,
			quote_id, quote_sender, quote_text, forwarded, for_me, received_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (chat_jid, id) DO UPDATE SET
			quote_id = CASE WHEN excluded.quote_id <> '' THEN excluded.quote_id ELSE messages.quote_id END,
			quote_sender = CASE WHEN excluded.quote_id <> '' THEN excluded.quote_sender ELSE messages.quote_sender END,
			quote_text = CASE WHEN excluded.quote_id <> '' THEN excluded.quote_text ELSE messages.quote_text END,
			forwarded = MAX(messages.forwarded, excluded.forwarded),
			for_me = MAX(messages.for_me, excluded.for_me),
			received_at = CASE WHEN messages.received_at > 0 THEN messages.received_at ELSE excluded.received_at END,
			media_type = CASE WHEN excluded.media_type <> '' THEN excluded.media_type ELSE messages.media_type END,
			media = COALESCE(excluded.media, messages.media),
			sender_name = CASE WHEN excluded.sender_name <> '' THEN excluded.sender_name ELSE messages.sender_name END,
			text = CASE WHEN messages.edited = 1 OR messages.deleted = 1 THEN messages.text ELSE excluded.text END,
			status = MAX(messages.status, excluded.status),
			read = MAX(messages.read, excluded.read)`,
		m.ChatJID, m.ID, m.SenderJID, m.SenderName, m.FromMe, m.TS.Unix(), m.Text, m.Status, m.Read, m.MediaType, m.Media,
		m.QuoteID, m.QuoteSender, m.QuoteText, m.Forwarded, m.ForMe(), unixOrZero(m.ReceivedAt))
	if err != nil {
		return err
	}
	if res, err := s.db.Exec(`DELETE FROM pending_stars WHERE chat_jid = ? AND msg_id = ?`, m.ChatJID, m.ID); err != nil {
		return err
	} else if n, _ := res.RowsAffected(); n > 0 {
		if _, err := s.db.Exec(`UPDATE messages SET starred = 1 WHERE chat_jid = ? AND id = ?`, m.ChatJID, m.ID); err != nil {
			return err
		}
	}
	return s.TouchChat(m.ChatJID, m.TS)
}

// Author says who wrote a stored message; ok is false when it isn't stored.
func (s *Store) Author(chatJID, id string) (senderJID string, fromMe, ok bool, err error) {
	err = s.db.QueryRow(`SELECT sender_jid, from_me FROM messages WHERE chat_jid = ? AND id = ?`, chatJID, id).Scan(&senderJID, &fromMe)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false, nil
	}
	return senderJID, fromMe, err == nil, err
}

func (s *Store) EditMessage(chatJID, id, text string) error {
	_, err := s.db.Exec(`UPDATE messages SET text = ?, edited = 1 WHERE chat_jid = ? AND id = ?`, text, chatJID, id)
	return err
}

func (s *Store) DeleteMessage(chatJID, id string) error {
	// keep text and media: the UI can still show what it said (show_deleted)
	_, err := s.db.Exec(`UPDATE messages SET deleted = 1 WHERE chat_jid = ? AND id = ?`, chatJID, id)
	return err
}

// SetStatus moves a message's ticks forward. "Failed" only replaces pending or
// sent (a late error can't undo a delivery), and a later receipt replaces
// "failed": the send can time out although the message arrived.
func (s *Store) SetStatus(chatJID, id string, status Status) error {
	var err error
	if status == StatusFailed {
		_, err = s.db.Exec(`UPDATE messages SET status = ? WHERE chat_jid = ? AND id = ? AND status < ?`,
			status, chatJID, id, StatusDelivered)
	} else {
		_, err = s.db.Exec(`UPDATE messages SET status = ? WHERE chat_jid = ? AND id = ? AND (status < ? OR status = ?)`,
			status, chatJID, id, status, StatusFailed)
	}
	return err
}

// SetStatusByIDs applies a delivery / read receipt (see SetStatus).
func (s *Store) SetStatusByIDs(ids []string, status Status) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`UPDATE messages SET status = ? WHERE id = ? AND from_me = 1 AND (status < ? OR status = ?)`,
			status, id, status, StatusFailed); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) MarkChatRead(jid string) error {
	if _, err := s.db.Exec(`UPDATE messages SET read = 1, read_at = ? WHERE chat_jid = ? AND read = 0`, time.Now().Unix(), jid); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE chats SET sync_unread = 0 WHERE jid = ?`, jid)
	return err
}

// MarkReadByIDs marks messages read at the given time (you read them on another device).
func (s *Store) MarkReadByIDs(chatJID string, ids []string, at time.Time) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`UPDATE messages SET read_at = CASE WHEN read = 0 OR read_at = 0 THEN ? ELSE read_at END, read = 1
			WHERE chat_jid = ? AND id = ? AND from_me = 0`, at.Unix(), chatJID, id); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`UPDATE chats SET sync_unread = 0 WHERE jid = ?`, chatJID)
	return err
}

func (s *Store) DeleteChat(jid string) error {
	if _, err := s.db.Exec(`DELETE FROM messages WHERE chat_jid = ?`, jid); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM drafts WHERE jid = ?`, jid); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM pins WHERE chat_jid = ?`, jid); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM chats WHERE jid = ?`, jid)
	return err
}

func (s *Store) MarkUnreadByIDs(chatJID string, ids []string) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`UPDATE messages SET read = 0 WHERE chat_jid = ? AND id = ?`, chatJID, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) UnreadIncoming(jid string) ([]Message, error) {
	rows, err := s.db.Query(`SELECT id, sender_jid FROM messages WHERE chat_jid = ? AND from_me = 0 AND read = 0`, jid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m := Message{ChatJID: jid}
		if err := rows.Scan(&m.ID, &m.SenderJID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) Chats() ([]Chat, error) {
	rows, err := s.db.Query(`
		SELECT c.jid, c.name, c.last_ts, c.pinned, c.archived, c.muted_until, c.is_group,
			MAX(c.sync_unread, (SELECT COUNT(*) FROM messages m WHERE m.chat_jid = c.jid AND m.from_me = 0 AND m.read = 0)),
			(SELECT COUNT(*) FROM messages m WHERE m.chat_jid = c.jid AND m.from_me = 0 AND m.read = 0 AND m.for_me = 1),
			COALESCE((SELECT m.deleted || '|' || m.text FROM messages m WHERE m.chat_jid = c.jid ORDER BY m.ts DESC, m.rowid DESC LIMIT 1), '')
		FROM chats c
		WHERE c.last_ts > 0
		ORDER BY c.pinned DESC, c.last_ts DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chat
	for rows.Next() {
		var c Chat
		var lastTS, muted int64
		if err := rows.Scan(&c.JID, &c.Name, &lastTS, &c.Pinned, &c.Archived, &muted, &c.IsGroup, &c.Unread, &c.UnreadForMe, &c.LastText); err != nil {
			return nil, err
		}
		if flag, text, ok := strings.Cut(c.LastText, "|"); ok {
			c.LastDeleted, c.LastText = flag == "1", text
		}
		c.LastTS = time.Unix(lastTS, 0)
		c.MutedUntil = time.Unix(muted, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Chat(jid string) (Chat, bool, error) {
	var c Chat
	var lastTS, muted int64
	err := s.db.QueryRow(`SELECT jid, name, last_ts, pinned, archived, muted_until, is_group FROM chats WHERE jid = ?`, jid).
		Scan(&c.JID, &c.Name, &lastTS, &c.Pinned, &c.Archived, &muted, &c.IsGroup)
	if err == sql.ErrNoRows {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	c.LastTS, c.MutedUntil = time.Unix(lastTS, 0), time.Unix(muted, 0)
	return c, true, nil
}

func (s *Store) Messages(jid string, limit int) ([]Message, error) {
	rows, err := s.db.Query(`
		SELECT id, sender_jid, sender_name, from_me, ts, text, status, read, edited, deleted, media_type,
			quote_id, quote_sender, quote_text, forwarded, starred, reactions
		FROM (SELECT rowid AS rid, * FROM messages WHERE chat_jid = ? ORDER BY ts DESC, rowid DESC LIMIT ?)
		ORDER BY ts ASC, rid ASC`, jid, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m := Message{ChatJID: jid}
		var ts int64
		var reactions string
		if err := rows.Scan(&m.ID, &m.SenderJID, &m.SenderName, &m.FromMe, &ts, &m.Text, &m.Status, &m.Read, &m.Edited, &m.Deleted, &m.MediaType,
			&m.QuoteID, &m.QuoteSender, &m.QuoteText, &m.Forwarded, &m.Starred, &reactions); err != nil {
			return nil, err
		}
		if reactions != "" {
			_ = json.Unmarshal([]byte(reactions), &m.Reactions)
		}
		m.TS = time.Unix(ts, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetStarred stars or unstars a message. A star for a message not stored yet
// (app state sync runs before history sync) waits until the message arrives.
func (s *Store) SetStarred(chatJID, id string, starred bool) error {
	res, err := s.db.Exec(`UPDATE messages SET starred = ? WHERE chat_jid = ? AND id = ?`, starred, chatJID, id)
	if err != nil {
		return err
	}
	if !starred {
		_, err = s.db.Exec(`DELETE FROM pending_stars WHERE chat_jid = ? AND msg_id = ?`, chatJID, id)
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.db.Exec(`INSERT INTO pending_stars (chat_jid, msg_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, chatJID, id)
	}
	return err
}

func (s *Store) SetReaction(chatJID, id, sender, emoji string) error {
	var raw string
	err := s.db.QueryRow(`SELECT reactions FROM messages WHERE chat_jid = ? AND id = ?`, chatJID, id).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	reactions := map[string]string{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &reactions)
	}
	if emoji == "" {
		delete(reactions, sender)
	} else {
		reactions[sender] = emoji
	}
	data, err := json.Marshal(reactions)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE messages SET reactions = ? WHERE chat_jid = ? AND id = ?`, string(data), chatJID, id)
	return err
}

// RecentMedia returns the newest messages of one media kind, across all chats.
func (s *Store) RecentMedia(kind string, limit int) ([]Message, error) {
	rows, err := s.db.Query(`SELECT chat_jid, id, ts FROM messages WHERE media_type = ? AND deleted = 0 AND media IS NOT NULL ORDER BY ts DESC LIMIT ?`, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var ts int64
		if err := rows.Scan(&m.ChatJID, &m.ID, &ts); err != nil {
			return nil, err
		}
		m.TS = time.Unix(ts, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Hit is a message that matched a search.
type Hit struct {
	ID string
	TS time.Time
}

// SearchMessages finds messages in one chat whose text contains query
// (case-insensitive for ASCII), oldest first. Deleted ones count only when
// withDeleted is set (show_deleted keeps showing them).
func (s *Store) SearchMessages(chatJID, query string, withDeleted bool) ([]Hit, error) {
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(query)
	rows, err := s.db.Query(`SELECT id, ts FROM messages
		WHERE chat_jid = ? AND text LIKE '%' || ? || '%' ESCAPE '\' AND (deleted = 0 OR ?)
		ORDER BY ts ASC, rowid ASC LIMIT 2000`, chatJID, esc, withDeleted)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		var ts int64
		if err := rows.Scan(&h.ID, &ts); err != nil {
			return nil, err
		}
		h.TS = time.Unix(ts, 0)
		out = append(out, h)
	}
	return out, rows.Err()
}

// CountSince counts a chat's messages at or after ts: how many to load so a
// message from ts is on screen.
func (s *Store) CountSince(chatJID string, ts time.Time) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE chat_jid = ? AND ts >= ?`, chatJID, ts.Unix()).Scan(&n)
	return n, err
}

func (s *Store) CountMessages(jid string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE chat_jid = ?`, jid).Scan(&n)
	return n, err
}

func (s *Store) Media(chatJID, id string) (string, []byte, error) {
	var kind string
	var data []byte
	err := s.db.QueryRow(`SELECT media_type, media FROM messages WHERE chat_jid = ? AND id = ?`, chatJID, id).Scan(&kind, &data)
	return kind, data, err
}

// SenderName returns a push name seen on a message from any of the given JIDs.
func (s *Store) SenderName(jids ...string) (string, error) {
	for _, jid := range jids {
		var name string
		err := s.db.QueryRow(`SELECT sender_name FROM messages WHERE sender_jid = ? AND sender_name <> '' LIMIT 1`, jid).Scan(&name)
		if err == nil {
			return name, nil
		}
		if err != sql.ErrNoRows {
			return "", err
		}
	}
	return "", nil
}

// MarkForMe flags unread incoming messages from before for_me was stored: text containing
// one of the given "@<id>" mentions, or (in groups) a reply to quoteSender.
func (s *Store) MarkForMe(mentions []string, quoteSender string) error {
	for _, at := range mentions {
		if _, err := s.db.Exec(`UPDATE messages SET for_me = 1 WHERE read = 0 AND from_me = 0 AND for_me = 0 AND instr(text, ?) > 0`, at); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`UPDATE messages SET for_me = 1 WHERE read = 0 AND from_me = 0 AND for_me = 0 AND quote_sender = ? AND chat_jid LIKE '%@g.us'`, quoteSender)
	return err
}

func (s *Store) LastMessage(jid string) (Message, bool, error) {
	m := Message{ChatJID: jid}
	var ts int64
	err := s.db.QueryRow(`SELECT id, sender_jid, from_me, ts FROM messages WHERE chat_jid = ? ORDER BY ts DESC, rowid DESC LIMIT 1`, jid).
		Scan(&m.ID, &m.SenderJID, &m.FromMe, &ts)
	if err == sql.ErrNoRows {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	m.TS = time.Unix(ts, 0)
	return m, true, nil
}
