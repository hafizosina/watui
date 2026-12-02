package store

import (
	"time"
)

const pinsSchema = `
CREATE TABLE IF NOT EXISTS pins (
	chat_jid  TEXT NOT NULL,
	msg_id    TEXT NOT NULL,
	pinned_at INTEGER NOT NULL DEFAULT 0,
	until     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (chat_jid, msg_id)
);
CREATE TABLE IF NOT EXISTS pending_stars (
	chat_jid TEXT NOT NULL,
	msg_id   TEXT NOT NULL,
	PRIMARY KEY (chat_jid, msg_id)
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);
`

// Done says whether a one-time job (named key) already ran.
func (s *Store) Done(key string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM meta WHERE key = ?`, key).Scan(&n)
	return n > 0, err
}

func (s *Store) MarkDone(key string) error {
	_, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?, '1') ON CONFLICT (key) DO NOTHING`, key)
	return err
}

// MaxPins is how many messages WhatsApp keeps pinned in one chat; a newer pin pushes out the oldest.
const MaxPins = 3

// PinMessage records a message pinned at `at` until `until`. An older pin event
// (history sync after a newer one) doesn't override a newer one.
func (s *Store) PinMessage(chatJID, id string, at, until time.Time) error {
	_, err := s.db.Exec(`INSERT INTO pins (chat_jid, msg_id, pinned_at, until) VALUES (?, ?, ?, ?)
		ON CONFLICT (chat_jid, msg_id) DO UPDATE SET pinned_at = excluded.pinned_at, until = excluded.until
		WHERE excluded.pinned_at >= pins.pinned_at`, chatJID, id, at.Unix(), until.Unix())
	return err
}

// UnpinMessage drops a pin made at or before `at`.
func (s *Store) UnpinMessage(chatJID, id string, at time.Time) error {
	_, err := s.db.Exec(`DELETE FROM pins WHERE chat_jid = ? AND msg_id = ? AND pinned_at <= ?`, chatJID, id, at.Unix())
	return err
}

const listCols = `m.id, m.sender_jid, m.sender_name, m.from_me, m.ts, m.text, m.media_type, m.deleted, m.starred`

func (s *Store) listMessages(chatJID, query string, args ...any) ([]Message, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m := Message{ChatJID: chatJID}
		var ts int64
		if err := rows.Scan(&m.ID, &m.SenderJID, &m.SenderName, &m.FromMe, &ts, &m.Text, &m.MediaType, &m.Deleted, &m.Starred); err != nil {
			return nil, err
		}
		m.TS = time.Unix(ts, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// PinnedMessages are the chat's pins that haven't expired, newest pin first.
func (s *Store) PinnedMessages(chatJID string) ([]Message, error) {
	return s.listMessages(chatJID, `SELECT `+listCols+` FROM pins p
		JOIN messages m ON m.chat_jid = p.chat_jid AND m.id = p.msg_id
		WHERE p.chat_jid = ? AND p.until > ?
		ORDER BY p.pinned_at DESC LIMIT ?`, chatJID, time.Now().Unix(), MaxPins)
}

// StarredMessages are the chat's starred messages, newest first.
func (s *Store) StarredMessages(chatJID string) ([]Message, error) {
	return s.listMessages(chatJID, `SELECT `+listCols+` FROM messages m
		WHERE m.chat_jid = ? AND m.starred = 1
		ORDER BY m.ts DESC, m.rowid DESC LIMIT 1000`, chatJID)
}

// MediaMessages are the chat's pictures, videos, voice notes, documents and stickers, newest first.
func (s *Store) MediaMessages(chatJID string) ([]Message, error) {
	return s.listMessages(chatJID, `SELECT `+listCols+` FROM messages m
		WHERE m.chat_jid = ? AND m.media_type <> '' AND m.deleted = 0
		ORDER BY m.ts DESC, m.rowid DESC LIMIT 2000`, chatJID)
}

// ListCounts is how many pinned, starred and media messages a chat has.
type ListCounts struct {
	Pinned, Starred, Media int
}

func (s *Store) ChatListCounts(chatJID string) (ListCounts, error) {
	var c ListCounts
	err := s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM (SELECT 1 FROM pins p JOIN messages m ON m.chat_jid = p.chat_jid AND m.id = p.msg_id
			WHERE p.chat_jid = ?1 AND p.until > ?2 LIMIT ?3)),
		(SELECT COUNT(*) FROM messages WHERE chat_jid = ?1 AND starred = 1),
		(SELECT COUNT(*) FROM messages WHERE chat_jid = ?1 AND media_type <> '' AND deleted = 0)`,
		chatJID, time.Now().Unix(), MaxPins).Scan(&c.Pinned, &c.Starred, &c.Media)
	return c, err
}
