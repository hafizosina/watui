package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hafizosina/watui/internal/store"
)

func TestChatMessageLists(t *testing.T) {
	m := testModel(t)
	const group = "1203630@g.us"
	st := m.wa.Store
	now := time.Now()
	if err := st.PutMessage(store.Message{ChatJID: group, ID: "img", SenderJID: "628222@s.whatsapp.net", TS: now.Add(-150 * time.Minute), Text: "[image] whiteboard", MediaType: "image"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PinMessage(group, "4", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStarred(group, "6", true); err != nil {
		t.Fatal(err)
	}
	m = step(m, tea.WindowSizeMsg{Width: 110, Height: 30}, ChangedMsg{}, key("enter"))
	if m.openJID != group {
		t.Fatalf("open = %q, want the group", m.openJID)
	}
	if !strings.Contains(m.headerView(80), "deploy result") {
		t.Fatalf("header should show the pinned message:\n%s", m.headerView(80))
	}

	m = step(m, key("P"))
	if m.menu == nil || len(m.menu.visible()) != 1 {
		t.Fatal("P should list the one pinned message")
	}
	m = step(m, key("enter"))
	if cur, _ := m.selected(); cur.ID != "4" {
		t.Fatalf("picking the pin should select it, got %q", cur.ID)
	}

	m = step(m, key("*"))
	if m.menu == nil || len(m.menu.visible()) != 1 || !strings.Contains(m.menu.visible()[0].label, "merged") {
		t.Fatal("* should list the starred message")
	}
	m = step(m, key("esc"), key("M"))
	if m.menu == nil || len(m.menu.visible()) != 1 || !strings.Contains(m.menu.visible()[0].label, "whiteboard") {
		t.Fatal("M should list the chat's media")
	}
	m = step(m, key("enter"))
	if cur, _ := m.selected(); cur.ID != "img" {
		t.Fatalf("picking media should select it, got %q", cur.ID)
	}
}

func TestHeaderPanel(t *testing.T) {
	m := testModel(t)
	const group = "1203630@g.us"
	if err := m.wa.Store.SetStarred(group, "6", true); err != nil {
		t.Fatal(err)
	}
	m = step(m, tea.WindowSizeMsg{Width: 140, Height: 30}, ChangedMsg{}, key("enter"))
	if !strings.Contains(m.headerView(130), "Starred 1") {
		t.Fatalf("header should count starred messages:\n%s", m.headerView(130))
	}
	ctrl := func(s string) tea.KeyMsg {
		return tea.KeyMsg{Type: map[string]tea.KeyType{"h": tea.KeyCtrlH, "j": tea.KeyCtrlJ, "k": tea.KeyCtrlK, "l": tea.KeyCtrlL}[s]}
	}
	m = step(m, ctrl("k"))
	if m.focus != focusHeader {
		t.Fatalf("ctrl+k from Messages should focus the header, focus=%v", m.focus)
	}
	m = step(m, key("l"), key("l"), key("enter"))
	if m.menu == nil || len(m.menu.visible()) != 1 || m.focus != focusChat {
		t.Fatal("Starred in the header should list the starred message")
	}
	m = step(m, key("esc"), ctrl("k"), ctrl("j"))
	if m.focus != focusChat {
		t.Fatalf("ctrl+j from the header should go back to Messages, focus=%v", m.focus)
	}
	m = step(m, ctrl("k"), ctrl("h"))
	if m.focus != focusProfiles {
		t.Fatalf("ctrl+h from the header should go to Profile, focus=%v", m.focus)
	}
	m = step(m, ctrl("l"))
	if m.focus != focusHeader {
		t.Fatalf("ctrl+l from Profile should go to the header, focus=%v", m.focus)
	}
	// Compose NORMAL: ctrl+k → Messages → header, ctrl+h → Chats
	m = step(m, ctrl("j"), key("i"), key("esc"), ctrl("k"))
	if m.mode != modeNormal || m.focus != focusChat {
		t.Fatalf("ctrl+k from Compose NORMAL should go to Messages, mode=%v focus=%v", m.mode, m.focus)
	}
	m = step(m, ctrl("k"))
	if m.focus != focusHeader {
		t.Fatal("then ctrl+k again should reach the header")
	}
	m = step(m, ctrl("j"), key("i"), key("esc"), ctrl("h"))
	if m.mode != modeNormal || m.focus != focusList {
		t.Fatalf("ctrl+h from Compose NORMAL should go to Chats, mode=%v focus=%v", m.mode, m.focus)
	}
}
