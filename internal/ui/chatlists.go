package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/hafizosina/watui/internal/store"
)

// loadPins reads the open chat's pinned messages (shown in the header and next to the message).
func (m *Model) loadPins() {
	m.pins, m.pinned, m.listCounts = nil, map[string]bool{}, store.ListCounts{}
	if m.openJID == "" || m.wa == nil {
		return
	}
	m.listCounts, _ = m.wa.Store.ChatListCounts(m.openJID)
	pins, err := m.wa.Store.PinnedMessages(m.openJID)
	if err != nil {
		return
	}
	m.pins = pins
	for _, p := range pins {
		m.pinned[p.ID] = true
	}
}

// listKind is one of the per-chat message lists: pinned, starred, media.
type listKind int

const (
	listPinned listKind = iota
	listStarred
	listMedia
)

// openMessageList opens the chat jid (if it isn't open) and shows one of its message lists;
// picking an entry jumps to that message.
func (m *Model) openMessageList(jid string, kind listKind) {
	if jid == "" {
		m.setFlash("no chat open", true)
		return
	}
	if m.openJID != jid {
		m.open(jid)
	}
	m.enterNormal()
	m.focus = focusChat
	var (
		msgs  []store.Message
		err   error
		title string
		none  string
	)
	switch kind {
	case listPinned:
		msgs, err = m.wa.Store.PinnedMessages(jid)
		title, none = "Pinned messages", "no pinned messages in this chat"
	case listStarred:
		msgs, err = m.wa.Store.StarredMessages(jid)
		title, none = "Starred messages", "no starred messages in this chat"
	case listMedia:
		msgs, err = m.wa.Store.MediaMessages(jid)
		title, none = "Media", "no pictures, videos, voice notes or files in this chat"
	}
	if err != nil {
		m.setFlash("load "+strings.ToLower(title)+": "+err.Error(), true)
		return
	}
	if len(msgs) == 0 {
		m.setFlash(none, false)
		return
	}
	items := make([]menuItem, 0, len(msgs))
	for _, msg := range msgs {
		msg := msg
		items = append(items, menuItem{label: m.listLabel(msg), run: func(m *Model) tea.Cmd {
			m.gotoMessage(msg)
			return nil
		}})
	}
	mn := &menu{title: fmt.Sprintf("%s (%d)", title, len(msgs)), items: items}
	if kind != listPinned {
		mn.title += " · type to search"
		mn.filterable = true
	}
	m.menu = mn
}

// listLabel is "02 Dec 15:04 · Who · text" for a message list entry.
func (m Model) listLabel(msg store.Message) string {
	who := "You"
	if !msg.FromMe {
		who = m.names[msg.ChatJID]
		if strings.HasSuffix(msg.ChatJID, "@g.us") && m.wa != nil {
			who = m.wa.ContactName(msg.SenderJID, msg.SenderName)
		}
	}
	text := strings.ReplaceAll(sanitize(m.withNames(msg.Text)), "\n", " ")
	if msg.Deleted {
		text = "⊘ " + text
	}
	return msg.TS.Local().Format("02 Jan 06 15:04") + " · " + sanitize(who) + " · " + ansi.Truncate(text, 60, "…")
}

// gotoMessage loads enough history to show msg and selects it.
func (m *Model) gotoMessage(msg store.Message) {
	m.ensureLoaded(store.Hit{ID: msg.ID, TS: msg.TS})
	m.jumpToMessage(msg.ID)
}

// pinLine is the header's "<pin> text" for the newest pin, "" when nothing is pinned.
func (m Model) pinLine() string {
	if len(m.pins) == 0 {
		return ""
	}
	text := strings.ReplaceAll(sanitize(m.withNames(m.pins[0].Text)), "\n", " ")
	line := iconPin + " " + text
	if n := len(m.pins); n > 1 {
		line = fmt.Sprintf("%s %d pinned · %s", iconPin, n, text)
	}
	return line
}

// headerItems are what the focused header offers, picked with h/l and enter.
func (m Model) headerItems() []string {
	c := m.listCounts
	info := "Contact info"
	if strings.HasSuffix(m.openJID, "@g.us") {
		info = "Group info"
	}
	return []string{
		info,
		fmt.Sprintf("%s Pinned %d", iconPin, c.Pinned),
		fmt.Sprintf("★ Starred %d", c.Starred),
		fmt.Sprintf("%s Media %d", iconFile, c.Media),
	}
}

func (m Model) headerKey(key string) (tea.Model, tea.Cmd) {
	n := len(m.headerItems())
	switch key {
	case "h", "left", "k", "up", "shift+tab":
		m.headerSel = (m.headerSel - 1 + n) % n
	case "l", "right", "j", "down", "tab":
		m.headerSel = (m.headerSel + 1) % n
	case "0", "^":
		m.headerSel = 0
	case "$":
		m.headerSel = n - 1
	case "enter", " ", "o":
		m.focus = focusChat
		switch m.headerSel {
		case 0:
			return m.runCommand("info")
		case 1:
			m.openMessageList(m.openJID, listPinned)
		case 2:
			m.openMessageList(m.openJID, listStarred)
		case 3:
			m.openMessageList(m.openJID, listMedia)
		}
	case "esc", "q":
		m.focus = focusChat
		m.renderMessages(false)
	}
	return m, nil
}
