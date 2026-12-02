package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func (m Model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.stepTo != "" && k.String() != "J" && k.String() != "K" {
		// any other key acts on the chat J/K stopped on
		settled := m.settleStep()
		next, cmd := m.handleKey(k)
		return next, tea.Batch(settled, cmd)
	}
	if m.menu != nil {
		return m.menuKey(k)
	}
	if m.stickers != nil {
		return m.stickerKey(k.String())
	}
	if k.String() == "ctrl+t" && m.focus == focusChat && m.info == nil && m.mode != modeCommand && m.mode != modeSearch && m.mode != modeMsgSearch {
		m.openStickers()
		return m, nil
	}
	if k.String() == "ctrl+x" && m.ringing != nil && m.mode != modeCommand && m.mode != modeSearch && m.mode != modeMsgSearch {
		return m.declineCall(m.ringing.profile, m.ringing.ev.CallID)
	}
	if m.mode == modeNormal || m.mode == modeInsert {
		switch k.String() {
		case "ctrl+g":
			if m.info == nil && !m.showHelp {
				m.toggleBigCompose()
				return m, nil
			}
		case "ctrl+h":
			if (m.focus == focusList || m.focus == focusProfiles) && m.mode == modeNormal {
				return m, tmuxPane("-L")
			}
			if m.focus == focusHeader && m.mode == modeNormal {
				m.focus = focusProfiles
				m.profCursor = m.active
				return m, nil
			}
			m.enterNormal()
			m.focus = focusList
			return m, nil
		case "ctrl+l":
			if m.focus == focusProfiles && m.mode == modeNormal && m.openJID != "" && m.info == nil {
				m.focus = focusHeader
				return m, nil
			}
			if (m.focus == focusList || m.focus == focusProfiles) && m.openJID != "" {
				m.enterNormal()
				m.focus = focusChat
				m.renderMessages(false)
				return m, m.markReadCmd()
			}
			m.enterNormal()
			return m, tmuxPane("-R")
		case "ctrl+k":
			switch {
			case m.mode == modeInsert && m.input.mode == vimNormal:
				m.enterNormal()
				m.focus = focusChat
				m.renderMessages(false)
				return m, nil
			case m.mode == modeNormal && m.focus == focusList:
				m.focus = focusProfiles
				m.profCursor = m.active
				return m, nil
			case m.mode == modeNormal && m.focus == focusChat && m.openJID != "" && m.info == nil:
				m.focus = focusHeader
				return m, nil
			case m.mode == modeNormal:
				return m, tmuxPane("-U")
			}
		case "ctrl+j":
			switch {
			case m.mode == modeNormal && m.focus == focusChat && m.openJID != "" && m.info == nil:
				m.enterCompose(vimNormal)
				return m, nil
			case m.mode == modeNormal && m.focus == focusProfiles:
				m.focus = focusList
				return m, nil
			case m.mode == modeNormal && m.focus == focusHeader:
				m.focus = focusChat
				m.renderMessages(false)
				return m, nil
			case m.mode == modeNormal:
				return m, tmuxPane("-D")
			case m.mode == modeInsert && m.input.mode == vimNormal:
				return m, tmuxPane("-D")
			}
		}
	}
	switch m.mode {
	case modeInsert:
		return m.insertKey(k)
	case modeCommand, modeSearch:
		return m.promptKey(k)
	case modeMsgSearch:
		return m.msgSearchKey(k)
	}
	if m.showHelp {
		m.showHelp = false
		return m, nil
	}
	if m.info != nil && m.focus == focusChat {
		if next, cmd, handled := m.infoKey(k.String()); handled {
			return next, cmd
		}
	}
	return m.normalKey(k)
}

func (m Model) emojiSuggestions() (int, string, []emojiEntry) {
	if m.input.mode != vimInsert {
		return 0, "", nil
	}
	from, query, ok := m.input.emojiQuery()
	if !ok || query == m.emojiHidden {
		return 0, "", nil
	}
	return from, query, emojiMatches(query, 8)
}

func (m Model) insertKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if next, handled := m.mentionKeyPress(k); handled {
		return next, nil
	}
	if from, query, list := m.emojiSuggestions(); len(list) > 0 {
		switch k.String() {
		case "tab", "ctrl+y":
			e := list[min(m.emojiSel, len(list)-1)]
			m.input.replaceBeforeCursor(from, e.glyph)
			m.emojiSel = 0
			return m, nil
		case "ctrl+n", "down":
			m.emojiSel = (m.emojiSel + 1) % len(list)
			return m, nil
		case "ctrl+p", "up", "shift+tab":
			m.emojiSel = (m.emojiSel - 1 + len(list)) % len(list)
			return m, nil
		case "esc", "ctrl+[":
			m.emojiHidden = query
			return m, nil
		}
	}
	switch k.String() {
	case "ctrl+s":
		text, mentions := m.input.SendValue()
		text = strings.TrimSpace(text)
		if len(m.attach) > 0 && m.openJID != "" {
			m.input.Reset()
			return m, m.sendFilesCmd(text)
		}
		if text == "" || m.openJID == "" {
			return m, nil
		}
		m.input.Reset()
		cmd := m.sendCmd(text, mentions)
		return m, cmd
	case "ctrl+e":
		return m, m.editorCmd()
	case "ctrl+v":
		return m, pasteCmd()
	case "p", "P":
		if m.input.mode == vimNormal && m.input.pending == "" {
			return m, vimPasteCmd(k.String())
		}
	case "1", "2", "3", "4":
		// panel shortcuts work from Compose's NORMAL too (it has no counts)
		if m.input.mode == vimNormal && m.input.pending == "" {
			m.enterNormal()
			return m.normalKey(k)
		}
	}
	if m.input.HandleKey(k) == editLeave {
		m.enterNormal()
	}
	m.emojiSel = 0
	m.mentionSel = 0
	return m, m.loadMembersCmd()
}

func (m Model) promptKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.mode == modeCommand {
		switch k.String() {
		case "tab", "ctrl+n", "shift+tab", "ctrl+p":
			list := m.commandSuggestions(m.cmdTyped)
			if len(list) == 0 {
				return m, nil
			}
			if k.String() == "tab" || k.String() == "ctrl+n" {
				if m.prompt.Value() != m.cmdTyped {
					m.cmdSel = (m.cmdSel + 1) % len(list)
				}
			} else {
				m.cmdSel = (m.cmdSel - 1 + len(list)) % len(list)
			}
			m.prompt.SetValue(list[m.cmdSel].value)
			m.prompt.CursorEnd()
			return m, nil
		}
	}
	switch k.String() {
	case "esc", "ctrl+c", "ctrl+[":
		if m.mode == modeSearch {
			m.filter = ""
			m.applyFilter()
		}
		m.enterNormal()
		return m, nil
	case "enter":
		value := m.prompt.Value()
		wasCommand := m.mode == modeCommand
		m.enterNormal()
		if wasCommand {
			return m.runCommand(strings.TrimSpace(value))
		}
		m.focus = focusList
		return m, nil
	case "backspace":
		if m.prompt.Value() == "" {
			if m.mode == modeSearch {
				m.filter = ""
				m.applyFilter()
			}
			m.enterNormal()
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.prompt, cmd = m.prompt.Update(k)
	m.cmdTyped, m.cmdSel = m.prompt.Value(), 0
	if m.mode == modeSearch {
		m.filter = m.prompt.Value()
		m.applyFilter()
	}
	return m, cmd
}

func (m Model) normalKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	if m.pendingG {
		m.pendingG = false
		switch key {
		case "g":
			m.top()
			return m, nil
		case "t":
			return m.stepProfile(1)
		case "T":
			return m.stepProfile(-1)
		}
	}
	switch key {
	case "ctrl+c":
		return m, tea.Quit
	case ":":
		m.mode = modeCommand
		m.prompt.SetValue("")
		m.cmdTyped, m.cmdSel = "", 0
		m.prompt.Focus()
		return m, nil
	case "/":
		if m.focus == focusChat && m.openJID != "" && m.info == nil {
			m.startMsgSearch()
			return m, nil
		}
		m.mode = modeSearch
		m.focus = focusList
		m.prompt.SetValue(m.filter)
		m.prompt.CursorEnd()
		m.prompt.Focus()
		return m, nil
	case "?":
		m.showHelp = true
		return m, nil
	case "g":
		m.pendingG = true
		return m, nil
	case "G":
		m.bottom()
		return m, nil
	case "tab":
		if m.focus != focusChat && m.openJID != "" {
			m.focus = focusChat
			return m, m.markReadCmd()
		}
		m.focus = focusList
		return m, nil
	case "1":
		m.focus = focusProfiles
		m.profCursor = m.active
		return m, nil
	case "2":
		m.focus = focusList
		return m, nil
	case "3":
		if m.openJID != "" {
			m.focus = focusChat
			m.renderMessages(false)
			return m, m.markReadCmd()
		}
		return m, nil
	case "4":
		m.enterInsert()
		return m, nil
	case "J":
		return m.stepChat(1)
	case "K":
		return m.stepChat(-1)
	case "e":
		if m.openJID != "" {
			m.focus = focusChat
			return m, m.editorCmd()
		}
		return m, nil
	}
	switch m.focus {
	case focusHeader:
		if m.openJID == "" {
			m.focus = focusList
			return m, nil
		}
		return m.headerKey(key)
	case focusProfiles:
		return m.profilesKey(key)
	case focusList:
		return m.listKey(key)
	}
	return m.chatKey(key)
}

func (m Model) listKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "j", "down":
		m.cursor++
	case "k", "up":
		m.cursor--
	case "ctrl+d":
		m.cursor += m.listRows() / 2
	case "ctrl+u":
		m.cursor -= m.listRows() / 2
	case "ctrl+f", "pgdown":
		m.cursor += m.listRows()
	case "ctrl+b", "pgup":
		m.cursor -= m.listRows()
	case "enter", "right", "o":
		if m.onSpecialRow() {
			m.toggleArchived()
			return m, nil
		}
		if c, ok := m.currentChat(); ok {
			m.open(c.JID)
			m.focus = focusChat
			return m, m.markReadCmd()
		}
	case "i", "a":
		if c, ok := m.currentChat(); ok {
			m.open(c.JID)
			m.enterInsert()
			return m, m.markReadCmd()
		}
	case "esc":
		if m.filter != "" {
			m.filter = ""
			m.applyFilter()
		}
	case "n":
		m.openNewChat()
		return m, nil
	case "p":
		if c, ok := m.currentChat(); ok && !m.onSpecialRow() {
			m.open(c.JID)
			m.focus = focusChat
			return m, tea.Batch(m.markReadCmd(), pasteCmd())
		}
	case " ", "m":
		m.openChatMenu()
		return m, nil
	case "A":
		m.toggleArchived()
	}
	m.clampCursor()
	return m, nil
}

func (m Model) chatKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "j", "down":
		m.moveSelection(1)
	case "k", "up":
		m.moveSelection(-1)
	case "ctrl+d":
		m.moveSelection(10)
	case "ctrl+u":
		m.moveSelection(-10)
	case "ctrl+f", "pgdown":
		m.moveSelection(25)
	case "ctrl+b", "pgup":
		m.moveSelection(-25)
	case " ", "m":
		if m.hasSelection() {
			m.openSelectionMenu()
		} else {
			m.openMessageMenu()
		}
	case "p":
		if m.openJID != "" {
			return m, pasteCmd()
		}
	case "u":
		return m, m.openFilePicker()
	case "P":
		m.openMessageList(m.openJID, listPinned)
	case "*":
		m.openMessageList(m.openJID, listStarred)
	case "M":
		m.openMessageList(m.openJID, listMedia)
	case "n", "N":
		if m.msgSearch != "" {
			m.stepHit(key == "n")
		}
	case "v":
		m.toggleMark()
	case "V":
		m.toggleRange()
	case "esc":
		if m.hasSelection() {
			m.clearSelection()
			return m, nil
		}
		if len(m.attach) > 0 {
			m.clearAttachments()
			m.setFlash("attachments dropped", false)
			return m, nil
		}
		if m.replyTo != nil || m.editing != nil {
			m.replyTo, m.editing = nil, nil
			m.input.Reset()
			return m, nil
		}
		if m.msgSearch != "" {
			m.clearMsgSearch()
			return m, nil
		}
		m.focus = focusList
	case "left", "q":
		m.focus = focusList
	case "i", "a", "enter":
		m.enterInsert()
	}
	return m, nil
}

const longScrollStep = 3

func (m *Model) moveSelection(delta int) {
	if len(m.messages) == 0 {
		return
	}
	if m.sel >= 0 && m.sel < len(m.spans) && (delta == 1 || delta == -1) {
		start, end := m.spans[m.sel][0], m.spans[m.sel][1]
		top, h := m.vp.YOffset, m.vp.Height
		if delta == 1 && end >= top+h {
			m.vp.SetYOffset(min(top+longScrollStep, end-h+1))
			return
		}
		if delta == -1 && start < top {
			m.vp.SetYOffset(max(top-longScrollStep, start))
			return
		}
	}
	if m.sel+delta < 0 && m.loadOlder() {
		return
	}
	next := max(0, min(len(m.messages)-1, m.sel+delta))
	if next == m.sel {
		return
	}
	m.sel = next
	m.renderMessages(false)
	m.revealSelection(delta < 0)
}

func (m *Model) revealSelection(fromBelow ...bool) {
	if m.sel < 0 || m.sel >= len(m.spans) {
		return
	}
	start, end := m.spans[m.sel][0], m.spans[m.sel][1]
	top, h := m.vp.YOffset, m.vp.Height
	tall := end-start+1 > h
	switch {
	case tall && len(fromBelow) > 0 && fromBelow[0]:
		if end >= top+h || end < top {
			m.vp.SetYOffset(end - h + 1)
		}
	case tall:
		if end < top || start >= top+h {
			m.vp.SetYOffset(start)
		}
	case start < top:
		m.vp.SetYOffset(start)
	case end >= top+h:
		m.vp.SetYOffset(end - h + 1)
	}
	if m.sel == len(m.messages)-1 && !tall {
		m.vp.GotoBottom()
	}
}

func (m *Model) top() {
	if m.focus == focusList {
		m.cursor = 0
		m.clampCursor()
		return
	}
	for m.loadOlder() && len(m.messages) < 5000 {
	}
	m.sel = 0
	m.renderMessages(false)
	m.vp.GotoTop()
}

func (m *Model) bottom() {
	if m.focus == focusList {
		m.cursor = len(m.chats) - 1
		m.clampCursor()
		return
	}
	m.sel = len(m.messages) - 1
	m.renderMessages(false)
	m.vp.GotoBottom()
}

// stepChatSettle is how long J/K wait for the next press before opening the
// chat under the cursor: holding J runs down the list without loading every
// chat on the way.
var stepChatSettle = 150 * time.Millisecond

type stepChatMsg struct{ seq int }

func (m Model) stepChat(delta int) (tea.Model, tea.Cmd) {
	if len(m.chats) == 0 {
		return m, nil
	}
	m.cursor += delta
	m.clampCursor()
	if m.onSpecialRow() {
		if delta < 0 || len(m.chats) < 2 {
			return m, nil
		}
		m.cursor++
	}
	c, ok := m.currentChat()
	if !ok {
		return m, nil
	}
	m.focus = focusChat
	m.stepSeq++
	if c.JID == m.openJID {
		m.stepTo = ""
		return m, nil
	}
	m.stepTo = c.JID
	seq := m.stepSeq
	return m, tea.Tick(stepChatSettle, func(time.Time) tea.Msg { return stepChatMsg{seq} })
}

// settleStep opens the chat J/K stopped on, if it hasn't been opened yet.
func (m *Model) settleStep() tea.Cmd {
	jid := m.stepTo
	if jid == "" {
		return nil
	}
	m.stepTo = ""
	m.open(jid)
	m.focus = focusChat
	return m.markReadCmd()
}

func (m Model) runCommand(cmd string) (tea.Model, tea.Cmd) {
	name, _, _ := strings.Cut(cmd, " ")
	switch name {
	case "":
		return m, nil
	case "q", "q!", "qa", "quit", "wq", "x":
		return m, tea.Quit
	case "h", "help":
		m.showHelp = true
		return m, nil
	case "new":
		m.openNewChat()
		return m, nil
	case "theme", "themes", "colorscheme", "colo":
		_, arg, _ := strings.Cut(cmd, " ")
		if arg = strings.TrimSpace(arg); arg == "" {
			m.openThemePicker()
			return m, nil
		}
		if err := m.setTheme(arg); err != nil {
			m.setFlash(err.Error(), true)
			return m, nil
		}
		m.setFlash("theme "+arg+" (for this session — set theme = "+arg+" in ~/.config/watui/config to keep it)", false)
		return m, nil
	case "big", "large":
		m.toggleBigCompose()
		return m, nil
	case "upload", "attach":
		_, arg, _ := strings.Cut(cmd, " ")
		if strings.TrimSpace(arg) == "" {
			return m, m.openFilePicker()
		}
		if m.openJID == "" {
			m.setFlash("open a chat first", true)
			return m, nil
		}
		files, err := uploadArgs(arg)
		if err != nil {
			m.setFlash(err.Error(), true)
			return m, nil
		}
		m.addAttachments(files)
		return m, nil
	case "sticker", "stickers":
		m.focus = focusChat
		m.openStickers()
		return m, nil
	case "info":
		if m.openJID == "" {
			return m, m.myInfoCmd()
		}
		if strings.HasSuffix(m.openJID, "@g.us") {
			return m, m.groupInfoCmd(m.openJID, m.names[m.openJID])
		}
		return m, m.personInfoCmd(m.openJID, m.names[m.openJID])
	case "me":
		return m, m.myInfoCmd()
	case "pinned", "starred", "media":
		jid := m.openJID
		if m.focus == focusList {
			if c, ok := m.currentChat(); ok {
				jid = c.JID
			}
		}
		m.openMessageList(jid, map[string]listKind{"pinned": listPinned, "starred": listStarred, "media": listMedia}[name])
		return m, nil
	case "group":
		_, name, _ := strings.Cut(cmd, " ")
		if len(m.pendingGroup) == 0 {
			m.setFlash("pick members first: n → + New group…", true)
			return m, nil
		}
		m.setFlash("creating group…", false)
		return m, m.createGroupCmd(strings.TrimSpace(name))
	case "profile", "profiles", "p":
		_, arg, _ := strings.Cut(cmd, " ")
		return m.profileCommand(arg)
	case "set":
		_, arg, _ := strings.Cut(cmd, " ")
		arg = strings.TrimSpace(arg)
		if arg == "" {
			m.setFlash(fmt.Sprintf("images=%s image_width=%d image_height=%d collapse_lines=%d notify=%s notify_sound=%s%s show_deleted=%s theme=%s", m.cfg.Images, m.cfg.ImageWidth, m.cfg.ImageHeight, m.cfg.CollapseLines, m.cfg.Notify, m.cfg.NotifySound, kindSounds(m.cfg), onOff(m.cfg.ShowDeleted), currentTheme), false)
			return m, nil
		}
		if err := m.cfg.Set(arg); err != nil {
			m.setFlash(err.Error(), true)
			return m, nil
		}
		// settings read only at startup: apply them now too
		switch key, _, _ := strings.Cut(arg, "="); strings.TrimSpace(key) {
		case "theme":
			if err := m.setTheme(m.cfg.Theme); err != nil {
				m.cfg.Theme = currentTheme // keep the theme that is actually showing
				m.setFlash(err.Error(), true)
				return m, nil
			}
		case "notify_sound", "notify_sound_personal", "notify_sound_mention", "notify_sound_group":
			ApplySounds(m.opts.Notifier, m.cfg)
		}
		if m.images != nil {
			m.images.Reset()
		}
		m.blocks = map[string]cachedBlock{}
		m.renderMessages(false)
		m.setFlash("set "+arg+" (for this session — edit ~/.config/watui/config to keep it)", false)
		return m, nil
	case "pause", "stop", "speed":
		if m.player == nil {
			return m, nil
		}
		if _, playing := m.player.State(); !playing {
			m.setFlash("nothing is playing", true)
			return m, nil
		}
		switch name {
		case "pause":
			return m, errCmd(m.player.TogglePause())
		case "stop":
			m.player.Stop()
			return m, nil
		}
		speed, err := m.player.CycleSpeed()
		if err != nil {
			return m, errCmd(err)
		}
		m.setFlash(fmt.Sprintf("speed %.1g×", speed), false)
		return m, nil
	case "archived":
		m.toggleArchived()
		return m, nil
	case "read":
		if m.openJID == "" {
			return m, nil
		}
		client, jid := m.wa, m.openJID
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			return actionDoneMsg{info: "marked as read", err: client.MarkRead(ctx, jid)}
		}
	case "pin", "unpin", "archive", "unarchive", "mute", "unmute":
		target := m.openJID
		if m.focus == focusList {
			if c, ok := m.currentChat(); ok {
				target = c.JID
			}
		}
		if target == "" {
			m.setFlash("no chat selected", true)
			return m, nil
		}
		return m, m.chatActionCmd(name, target)
	}
	m.setFlash("unknown command: "+cmd, true)
	return m, nil
}

func tmuxPane(dir string) tea.Cmd {
	if os.Getenv("TMUX") == "" {
		return nil
	}
	return func() tea.Msg {
		_ = exec.Command("tmux", "select-pane", dir).Run()
		return nil
	}
}

func (m Model) chatActionCmd(action, jid string) tea.Cmd {
	client := m.wa
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var err error
		switch action {
		case "pin":
			err = client.SetPinned(ctx, jid, true)
		case "unpin":
			err = client.SetPinned(ctx, jid, false)
		case "archive":
			err = client.SetArchived(ctx, jid, true)
		case "unarchive":
			err = client.SetArchived(ctx, jid, false)
		case "mute":
			err = client.SetMuted(ctx, jid, true)
		case "unmute":
			err = client.SetMuted(ctx, jid, false)
		}
		return actionDoneMsg{info: action + " done", err: err}
	}
}
