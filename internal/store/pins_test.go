package store

import (
	"testing"
	"time"
)

func TestPinsStarredMedia(t *testing.T) {
	s := testStore(t)
	const chat = "1203630@g.us"
	now := time.Now()
	for i, id := range []string{"a", "b", "c", "d", "e"} {
		m := Message{ChatJID: chat, ID: id, SenderJID: "628222@s.whatsapp.net", TS: now.Add(time.Duration(i) * time.Minute), Text: "msg " + id}
		if id == "b" || id == "d" {
			m.MediaType, m.Text = "image", "[image] pic "+id
		}
		if err := s.PutMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(msgs []Message, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, m := range msgs {
			out += m.ID
		}
		return out
	}

	// newest pin first, expired ones gone, an older event doesn't undo a newer one
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PinMessage(chat, "a", now.Add(-time.Hour), now.Add(time.Hour)))
	must(s.PinMessage(chat, "c", now, now.Add(time.Hour)))
	must(s.PinMessage(chat, "e", now.Add(-48*time.Hour), now.Add(-24*time.Hour)))
	if got := ids(s.PinnedMessages(chat)); got != "ca" {
		t.Fatalf("pinned = %q, want ca", got)
	}
	must(s.UnpinMessage(chat, "c", now.Add(-time.Minute))) // older than the pin: ignored
	must(s.UnpinMessage(chat, "a", now))
	if got := ids(s.PinnedMessages(chat)); got != "c" {
		t.Fatalf("pinned after unpin = %q, want c", got)
	}

	must(s.SetStarred(chat, "a", true))
	must(s.SetStarred(chat, "d", true))
	if got := ids(s.StarredMessages(chat)); got != "da" {
		t.Fatalf("starred = %q, want da", got)
	}

	must(s.DeleteMessage(chat, "b"))
	if got := ids(s.MediaMessages(chat)); got != "d" {
		t.Fatalf("media = %q, want d (b is deleted)", got)
	}

	must(s.DeleteChat(chat))
	if got := ids(s.PinnedMessages(chat)); got != "" {
		t.Fatalf("pins should go with the chat, got %q", got)
	}
}

func TestStarBeforeMessage(t *testing.T) {
	s := testStore(t)
	const chat = "628111@s.whatsapp.net"
	if err := s.SetStarred(chat, "x", true); err != nil {
		t.Fatal(err)
	}
	if err := s.PutMessage(Message{ChatJID: chat, ID: "x", TS: time.Now(), Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.StarredMessages(chat)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("a star that came first should apply when the message arrives: %v %v", msgs, err)
	}
	if done, _ := s.Done("job"); done {
		t.Fatal("job not run yet")
	}
	if err := s.MarkDone("job"); err != nil {
		t.Fatal(err)
	}
	if done, _ := s.Done("job"); !done {
		t.Fatal("job should be done")
	}
}
