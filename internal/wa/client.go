package wa

import (
	"context"
	"sort"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"github.com/hafizosina/watui/internal/store"
)

type State int

const (
	StateConnecting State = iota
	StateConnected
	StateDisconnected
	StateLoggedOut
)

type Client struct {
	WA    *whatsmeow.Client
	Store *store.Store
	log   waLog.Logger

	changed chan struct{}

	mu       sync.Mutex
	incoming func(store.Message)
	onCall   func(CallEvent)
	calls    map[string]*callState
	picURLs  map[string]string
	state    State
	syncing  bool
	lastSync time.Time
	groups   map[types.JID]bool
	mentions map[string]mentionName

	backfillOnce sync.Once
}

func New(wa *whatsmeow.Client, st *store.Store, log waLog.Logger) *Client {
	c := &Client{
		WA:      wa,
		Store:   st,
		log:     log,
		changed: make(chan struct{}, 1),
		groups:  map[types.JID]bool{},
		calls:   map[string]*callState{},
		picURLs: map[string]string{},
	}
	wa.AddEventHandler(c.handle)
	return c
}

// OnIncoming is called for every new live message from someone else.
func (c *Client) OnIncoming(fn func(store.Message)) {
	c.mu.Lock()
	c.incoming = fn
	c.mu.Unlock()
}

func (c *Client) Changed() <-chan struct{} {
	return c.changed
}

func (c *Client) Notify() {
	c.notify()
}

func (c *Client) notify() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *Client) State() (State, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	syncing := c.syncing && time.Since(c.lastSync) < 5*time.Second
	return c.state, syncing
}

func (c *Client) setState(s State) {
	c.mu.Lock()
	c.state = s
	c.mu.Unlock()
	c.notify()
}

func (c *Client) handle(evt any) {
	ctx := context.Background()
	switch e := evt.(type) {
	case *events.Connected:
		c.setState(StateConnected)
		go c.loadGroupNames(ctx)
		c.backfillOnce.Do(func() {
			go c.backfillForMe()
			go c.resyncStarsOnce(ctx)
		})
	case *events.Disconnected:
		c.setState(StateDisconnected)
	case *events.StreamReplaced:
		c.setState(StateDisconnected)
	case *events.LoggedOut:
		c.setState(StateLoggedOut)
	case *events.Message:
		c.onMessage(ctx, e, false)
		c.notify()
	case *events.HistorySync:
		c.mu.Lock()
		c.syncing = true
		c.lastSync = time.Now()
		c.mu.Unlock()
		c.onHistorySync(ctx, e.Data)
		c.notify()
	case *events.Receipt:
		c.onReceipt(ctx, e)
		c.notify()
	case *events.Pin:
		jid := c.normalize(ctx, e.JID)
		c.ensureChat(ctx, jid)
		c.check(c.Store.SetPinned(jid.String(), e.Action.GetPinned()))
		c.notify()
	case *events.Archive:
		jid := c.normalize(ctx, e.JID)
		c.ensureChat(ctx, jid)
		c.check(c.Store.SetArchived(jid.String(), e.Action.GetArchived()))
		c.notify()
	case *events.Mute:
		jid := c.normalize(ctx, e.JID)
		c.ensureChat(ctx, jid)
		until := time.Time{}
		if e.Action.GetMuted() {
			until = time.Unix(e.Action.GetMuteEndTimestamp(), 0)
			if e.Action.GetMuteEndTimestamp() <= 0 {
				until = store.MutedForever
			}
		}
		c.check(c.Store.SetMutedUntil(jid.String(), until))
		c.notify()
	case *events.MarkChatAsRead:
		jid := c.normalize(ctx, e.JID)
		if e.Action.GetRead() {
			c.check(c.Store.MarkChatRead(jid.String()))
		} else {
			c.check(c.Store.SetSyncUnread(jid.String(), 1))
		}
		c.notify()
	case *events.DeleteChat:
		jid := c.normalize(ctx, e.JID)
		c.check(c.Store.DeleteChat(jid.String()))
		c.notify()
	case *events.CallOffer:
		c.callOffer(ctx, e.BasicCallMeta, isVideoOffer(e.Data))
	case *events.CallOfferNotice:
		c.callOffer(ctx, e.BasicCallMeta, e.Media == "video")
	case *events.CallAccept:
		c.callSettled(e.CallID, OutcomeAnswered)
	case *events.CallReject:
		c.callSettled(e.CallID, OutcomeDeclined)
	case *events.CallTerminate:
		c.callEnded(e.CallID)
	case *events.Star:
		chat := c.normalize(ctx, e.ChatJID)
		c.check(c.Store.SetStarred(chat.String(), e.MessageID, e.Action.GetStarred()))
		c.notify()
	case *events.Contact, *events.PushName:
		c.notify()
	case *events.GroupInfo:
		if e.Name != nil {
			c.check(c.Store.SetChatName(e.JID.String(), e.Name.Name))
			c.notify()
		}
	case *events.JoinedGroup:
		c.ensureChat(ctx, e.JID)
		c.check(c.Store.SetChatName(e.JID.String(), e.GroupName.Name))
		c.notify()
	}
}

func (c *Client) check(err error) {
	if err != nil {
		c.log.Errorf("store: %v", err)
	}
}

func (c *Client) normalize(ctx context.Context, jid types.JID) types.JID {
	jid = jid.ToNonAD()
	if jid.Server == types.HiddenUserServer && c.WA.Store.LIDs != nil {
		pn, err := c.WA.Store.LIDs.GetPNForLID(ctx, jid)
		if err == nil && !pn.IsEmpty() {
			return pn.ToNonAD()
		}
	}
	return jid
}

func (c *Client) ensureChat(ctx context.Context, jid types.JID) {
	c.check(c.Store.EnsureChat(jid.String(), jid.Server == types.GroupServer))
}

func skipChat(jid types.JID) bool {
	return jid == types.StatusBroadcastJID || jid.Server == types.BroadcastServer || jid.Server == types.NewsletterServer
}

func (c *Client) onMessage(ctx context.Context, e *events.Message, history bool) {
	chat := c.normalize(ctx, e.Info.Chat)
	if skipChat(chat) {
		return
	}
	if pm := e.Message.GetProtocolMessage(); pm != nil {
		c.onProtocol(ctx, chat, e.Info, pm)
		return
	}
	if r := e.Message.GetReactionMessage(); r != nil {
		sender := c.normalize(ctx, e.Info.Sender)
		if e.Info.IsFromMe {
			sender = c.ownJID()
		}
		c.check(c.Store.SetReaction(chat.String(), r.GetKey().GetID(), sender.String(), r.GetText()))
		return
	}
	if e.Message.GetEncReactionMessage() != nil {
		return
	}
	if history && e.SourceWebMsg != nil {
		if p := e.SourceWebMsg.GetPinInChat(); p != nil {
			c.onHistoryPin(chat, e.Info.ID, p)
		}
	}
	if p := e.Message.GetPinInChatMessage(); p != nil {
		c.onPin(chat, e, p)
		return
	}
	text := messageText(e.Message)
	if text == "" {
		return
	}
	mediaType, mediaData := mediaOf(e.Message)
	var quoteID, quoteSender, quoteText string
	ci := contextInfo(e.Message)
	if ci.GetStanzaID() != "" {
		quoteID = ci.GetStanzaID()
		quoteText = messageText(ci.GetQuotedMessage())
		if p, err := types.ParseJID(ci.GetParticipant()); err == nil {
			quoteSender = c.normalize(ctx, p).String()
		}
	}
	sender := c.normalize(ctx, e.Info.Sender)
	// a message you sent from your phone arrives here as a copy: it is sent (✓), and
	// only the recipient's receipts make it delivered (✓✓) or read
	status := store.StatusSent
	if history && e.SourceWebMsg != nil {
		status = webStatus(e.SourceWebMsg.GetStatus())
	}
	c.ensureChat(ctx, chat)
	if !chat.IsEmpty() && chat.Server == types.DefaultUserServer && !e.Info.IsFromMe {
		c.check(c.Store.SetChatNameIfEmpty(chat.String(), c.contactName(ctx, sender, e.Info.PushName)))
	}
	msg := store.Message{
		ChatJID:     chat.String(),
		ID:          e.Info.ID,
		SenderJID:   sender.String(),
		SenderName:  e.Info.PushName,
		FromMe:      e.Info.IsFromMe,
		TS:          e.Info.Timestamp,
		Text:        text,
		Status:      status,
		Read:        e.Info.IsFromMe || history,
		MediaType:   mediaType,
		Media:       mediaData,
		QuoteID:     quoteID,
		QuoteSender: quoteSender,
		QuoteText:   quoteText,
		Forwarded:   ci.GetIsForwarded(),
	}
	if !e.Info.IsFromMe && !history {
		msg.ReceivedAt = time.Now()
	}
	if !e.Info.IsFromMe {
		msg.MentionsMe = c.mentionsMe(ctx, ci.GetMentionedJID())
		msg.RepliesMe = quoteSender != "" && quoteSender == c.ownJID().String()
	}
	c.check(c.Store.PutMessage(msg))
	if history && e.SourceWebMsg.GetStarred() {
		c.check(c.Store.SetStarred(msg.ChatJID, msg.ID, true))
	}
	if !history && !e.Info.IsFromMe {
		c.mu.Lock()
		fn := c.incoming
		c.mu.Unlock()
		if fn != nil {
			fn(msg)
		}
	}
}

func webStatus(s waWeb.WebMessageInfo_Status) store.Status {
	switch s {
	case 0:
		return store.StatusFailed
	case 1:
		return store.StatusPending
	case 2:
		return store.StatusSent
	case 3:
		return store.StatusDelivered
	default:
		return store.StatusRead
	}
}

func (c *Client) onProtocol(ctx context.Context, chat types.JID, info types.MessageInfo, p *waE2E.ProtocolMessage) {
	id := p.GetKey().GetID()
	switch p.GetType() {
	case waE2E.ProtocolMessage_REVOKE:
		if c.mayChange(ctx, chat, id, info, true) {
			c.check(c.Store.DeleteMessage(chat.String(), id))
		}
	case waE2E.ProtocolMessage_MESSAGE_EDIT:
		if text := messageText(p.GetEditedMessage()); text != "" && c.mayChange(ctx, chat, id, info, false) {
			c.check(c.Store.EditMessage(chat.String(), id, text))
		}
	}
}

// mayChange reports whether the sender of an edit / delete is allowed to touch
// message id: only its author may edit it; a group admin may also delete it.
// Without this any chat member could rewrite anyone's messages in watui.
func (c *Client) mayChange(ctx context.Context, chat types.JID, id string, info types.MessageInfo, isDelete bool) bool {
	author, fromMe, ok, err := c.Store.Author(chat.String(), id)
	if err != nil || !ok {
		return false // nothing stored to change
	}
	if fromMe || info.IsFromMe {
		return fromMe && info.IsFromMe // our own messages: only our own devices
	}
	if c.sameUser(ctx, author, info) {
		return true
	}
	if isDelete && chat.Server == types.GroupServer {
		return c.isGroupAdmin(ctx, chat, info)
	}
	c.log.Warnf("ignored %s of %s in %s by %s: not the author", map[bool]string{true: "delete", false: "edit"}[isDelete], id, chat, info.Sender)
	return false
}

// sameUser compares a stored sender with the sender of an incoming message,
// trying both its phone-number and LID forms.
func (c *Client) sameUser(ctx context.Context, stored string, info types.MessageInfo) bool {
	for _, j := range []types.JID{info.Sender, info.SenderAlt} {
		if j.IsEmpty() {
			continue
		}
		if c.normalize(ctx, j).String() == stored || j.ToNonAD().String() == stored {
			return true
		}
	}
	return false
}

func (c *Client) isGroupAdmin(ctx context.Context, group types.JID, info types.MessageInfo) bool {
	g, err := c.WA.GetGroupInfo(ctx, group)
	if err != nil {
		return false
	}
	for _, p := range g.Participants {
		if !p.IsAdmin && !p.IsSuperAdmin {
			continue
		}
		for _, j := range []types.JID{p.JID, p.PhoneNumber, p.LID} {
			if j.IsEmpty() {
				continue
			}
			if c.sameUser(ctx, c.normalize(ctx, j).String(), info) {
				return true
			}
		}
	}
	return false
}

// historyOldestFirst parses a conversation's history and orders it oldest
// first, so messages are stored (and tie-broken by rowid) in the order they
// were sent — even several within the same second: WhatsApp's MsgOrderID
// breaks the tie, else its own list order (which is newest first).
func (c *Client) historyOldestFirst(chat types.JID, msgs []*waHistorySync.HistorySyncMsg) []*events.Message {
	type item struct {
		evt   *events.Message
		order uint64
		idx   int
	}
	var items []item
	for i, hm := range msgs {
		evt, err := c.WA.ParseWebMessage(chat, hm.GetMessage())
		if err != nil {
			continue
		}
		items = append(items, item{evt, hm.GetMsgOrderID(), i})
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if !a.evt.Info.Timestamp.Equal(b.evt.Info.Timestamp) {
			return a.evt.Info.Timestamp.Before(b.evt.Info.Timestamp)
		}
		if a.order != b.order {
			return a.order < b.order
		}
		return a.idx > b.idx
	})
	out := make([]*events.Message, len(items))
	for i, it := range items {
		out[i] = it.evt
	}
	return out
}

func (c *Client) onHistorySync(ctx context.Context, data *waHistorySync.HistorySync) {
	for _, pn := range data.GetPushnames() {
		if c.WA.Store.Contacts == nil {
			break
		}
		jid, err := types.ParseJID(pn.GetID())
		if err == nil && pn.GetPushname() != "" {
			_, _, _ = c.WA.Store.Contacts.PutPushName(ctx, jid, pn.GetPushname())
		}
	}
	for _, conv := range data.GetConversations() {
		raw, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		chat := c.normalize(ctx, raw)
		if skipChat(chat) {
			continue
		}
		c.ensureChat(ctx, chat)
		name := conv.GetName()
		if name == "" {
			name = conv.GetDisplayName()
		}
		c.check(c.Store.SetChatNameIfEmpty(chat.String(), name))
		if conv.GetPinned() > 0 {
			c.check(c.Store.SetPinned(chat.String(), true))
		}
		if conv.GetArchived() {
			c.check(c.Store.SetArchived(chat.String(), true))
		}
		if conv.GetMuteEndTime() > 0 {
			c.check(c.Store.SetMutedUntil(chat.String(), time.Unix(int64(conv.GetMuteEndTime()), 0)))
		}
		if ts := conv.GetConversationTimestamp(); ts > 0 {
			c.check(c.Store.TouchChat(chat.String(), time.Unix(int64(ts), 0)))
		}

		parsed := c.historyOldestFirst(raw, conv.GetMessages())
		for _, evt := range parsed {
			c.onMessage(ctx, evt, true)
		}
		// the newest incoming messages are the unread ones
		unread := int(conv.GetUnreadCount())
		var unreadIDs []string
		for i := len(parsed) - 1; i >= 0 && len(unreadIDs) < unread; i-- {
			if !parsed[i].Info.IsFromMe {
				unreadIDs = append(unreadIDs, parsed[i].Info.ID)
			}
		}
		if unread > 0 {
			c.check(c.Store.SetSyncUnread(chat.String(), unread))
			c.check(c.Store.MarkUnreadByIDs(chat.String(), unreadIDs))
		}
	}
}

func (c *Client) onReceipt(ctx context.Context, e *events.Receipt) {
	at := e.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	switch e.Type {
	case types.ReceiptTypeDelivered:
		if e.IsFromMe {
			return // your own phone/other devices got the copy; the recipient may not have it yet
		}
		c.check(c.Store.SetStatusByIDs(e.MessageIDs, store.StatusDelivered))
		c.putReceipt(ctx, e, store.ReceiptDelivered, at)
	case types.ReceiptTypeRead, types.ReceiptTypePlayed:
		if e.IsFromMe {
			chat := c.normalize(ctx, e.Chat)
			c.check(c.Store.MarkReadByIDs(chat.String(), e.MessageIDs, at))
			return
		}
		c.check(c.Store.SetStatusByIDs(e.MessageIDs, store.StatusRead))
		kind := store.ReceiptRead
		if e.Type == types.ReceiptTypePlayed {
			kind = store.ReceiptPlayed
		}
		c.putReceipt(ctx, e, kind, at)
	case types.ReceiptTypeReadSelf:
		chat := c.normalize(ctx, e.Chat)
		c.check(c.Store.MarkReadByIDs(chat.String(), e.MessageIDs, at))
	}
}

// putReceipt keeps who got/read your message and when, for Message info.
func (c *Client) putReceipt(ctx context.Context, e *events.Receipt, kind string, at time.Time) {
	if e.IsFromMe {
		return // your own other devices
	}
	chat := c.normalize(ctx, e.Chat)
	user := c.normalize(ctx, e.Sender)
	if user.IsEmpty() {
		user = chat
	}
	c.check(c.Store.PutReceipt(chat.String(), e.MessageIDs, user.String(), kind, at))
}

func (c *Client) loadGroupNames(ctx context.Context) {
	groups, err := c.WA.GetJoinedGroups(ctx)
	if err != nil {
		c.log.Warnf("joined groups: %v", err)
		return
	}
	for _, g := range groups {
		c.ensureChat(ctx, g.JID)
		c.check(c.Store.SetChatName(g.JID.String(), g.Name))
	}
	c.notify()
}

func (c *Client) contact(ctx context.Context, jid types.JID) (types.ContactInfo, bool) {
	if c.WA.Store.Contacts == nil {
		return types.ContactInfo{}, false
	}
	info, err := c.WA.Store.Contacts.GetContact(ctx, jid)
	return info, err == nil && info.Found
}

func (c *Client) contactName(ctx context.Context, jid types.JID, fallback string) string {
	if info, ok := c.contact(ctx, jid); ok {
		for _, n := range []string{info.FullName, info.FirstName, info.PushName, info.BusinessName} {
			if n != "" {
				return n
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	if jid.Server == types.DefaultUserServer {
		return "+" + jid.User
	}
	return jid.User
}

func (c *Client) Me() string {
	if c.WA.Store.PushName != "" {
		return c.WA.Store.PushName
	}
	if c.WA.Store.ID != nil {
		return "+" + c.WA.Store.ID.User
	}
	return ""
}

func (c *Client) ContactName(jid string, fallback string) string {
	parsed, err := types.ParseJID(jid)
	if err != nil {
		return fallback
	}
	return c.contactName(context.Background(), parsed, fallback)
}

func (c *Client) ChatName(chat store.Chat) string {
	jid, err := types.ParseJID(chat.JID)
	if err != nil {
		return chat.JID
	}
	if jid.Server == types.DefaultUserServer {
		if jid == c.WA.Store.GetJID().ToNonAD() {
			return "You"
		}
		info, ok := c.contact(context.Background(), jid)
		if ok && (info.FullName != "" || info.FirstName != "") {
			if info.FullName != "" {
				return info.FullName
			}
			return info.FirstName
		}
	}
	if chat.Name != "" {
		return chat.Name
	}
	return c.contactName(context.Background(), jid, "")
}

// Send sends a text message; mentions are the JIDs of people @mentioned in it
// (the text carries "@" + their JID user).
func (c *Client) Send(ctx context.Context, chatJID, text string, mentions []string) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	id := c.WA.GenerateMessageID()
	own := c.WA.Store.GetJID().ToNonAD()
	msg := store.Message{
		ChatJID:   chatJID,
		ID:        id,
		SenderJID: own.String(),
		FromMe:    true,
		TS:        time.Now(),
		Text:      text,
		Status:    store.StatusPending,
		Read:      true,
	}
	c.check(c.Store.PutMessage(msg))
	c.notify()
	content := &waE2E.Message{Conversation: proto.String(text)}
	if len(mentions) > 0 {
		content = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(text),
			ContextInfo: &waE2E.ContextInfo{MentionedJID: mentions},
		}}
	}
	_, err = c.WA.SendMessage(ctx, jid, content, whatsmeow.SendRequestExtra{ID: id})
	if err != nil {
		c.check(c.Store.SetStatus(chatJID, id, store.StatusFailed))
		c.notify()
		return err
	}
	c.check(c.Store.SetStatus(chatJID, id, store.StatusSent))
	c.notify()
	return nil
}

func (c *Client) MarkRead(ctx context.Context, chatJID string) error {
	unread, err := c.Store.UnreadIncoming(chatJID)
	if err != nil {
		return err
	}
	if err := c.Store.MarkChatRead(chatJID); err != nil {
		return err
	}
	c.notify()
	if len(unread) == 0 {
		return nil
	}
	chat, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	bySender := map[string][]types.MessageID{}
	for _, m := range unread {
		bySender[m.SenderJID] = append(bySender[m.SenderJID], m.ID)
	}
	for senderJID, ids := range bySender {
		sender := types.EmptyJID
		if chat.Server == types.GroupServer {
			sender, _ = types.ParseJID(senderJID)
		}
		if err := c.WA.MarkRead(ctx, ids, time.Now(), chat, sender); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) SetPinned(ctx context.Context, chatJID string, pinned bool) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	if err := c.WA.SendAppState(ctx, appstate.BuildPin(jid, pinned)); err != nil {
		return err
	}
	c.check(c.Store.SetPinned(chatJID, pinned))
	c.notify()
	return nil
}

func (c *Client) SetArchived(ctx context.Context, chatJID string, archived bool) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	last, ok, err := c.Store.LastMessage(chatJID)
	if err != nil {
		return err
	}
	var key *waCommon.MessageKey
	ts := time.Now()
	if ok {
		ts = last.TS
		key = &waCommon.MessageKey{
			RemoteJID: proto.String(chatJID),
			FromMe:    proto.Bool(last.FromMe),
			ID:        proto.String(last.ID),
		}
	}
	if err := c.WA.SendAppState(ctx, appstate.BuildArchive(jid, archived, ts, key)); err != nil {
		return err
	}
	c.check(c.Store.SetArchived(chatJID, archived))
	c.notify()
	return nil
}

func (c *Client) SetMuted(ctx context.Context, chatJID string, muted bool) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	if err := c.WA.SendAppState(ctx, appstate.BuildMute(jid, muted, 0)); err != nil {
		return err
	}
	until := time.Time{}
	if muted {
		until = store.MutedForever
	}
	c.check(c.Store.SetMutedUntil(chatJID, until))
	c.notify()
	return nil
}

func (c *Client) lastKey(chatJID string) (time.Time, *waCommon.MessageKey, error) {
	last, ok, err := c.Store.LastMessage(chatJID)
	if err != nil || !ok {
		return time.Now(), nil, err
	}
	return last.TS, &waCommon.MessageKey{
		RemoteJID: proto.String(chatJID),
		FromMe:    proto.Bool(last.FromMe),
		ID:        proto.String(last.ID),
	}, nil
}

func (c *Client) MuteFor(ctx context.Context, chatJID string, d time.Duration) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	if err := c.WA.SendAppState(ctx, appstate.BuildMute(jid, true, d)); err != nil {
		return err
	}
	until := store.MutedForever
	if d > 0 {
		until = time.Now().Add(d)
	}
	c.check(c.Store.SetMutedUntil(chatJID, until))
	c.notify()
	return nil
}

func (c *Client) MarkUnread(ctx context.Context, chatJID string) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	ts, key, err := c.lastKey(chatJID)
	if err != nil {
		return err
	}
	if err := c.WA.SendAppState(ctx, appstate.BuildMarkChatAsRead(jid, false, ts, key)); err != nil {
		return err
	}
	c.check(c.Store.SetSyncUnread(chatJID, 1))
	c.notify()
	return nil
}

func (c *Client) DeleteChat(ctx context.Context, chatJID string) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	ts, key, err := c.lastKey(chatJID)
	if err != nil {
		return err
	}
	if err := c.WA.SendAppState(ctx, appstate.BuildDeleteChat(jid, ts, key, true)); err != nil {
		return err
	}
	c.check(c.Store.DeleteChat(chatJID))
	c.notify()
	return nil
}

func (c *Client) LeaveGroup(ctx context.Context, chatJID string) error {
	jid, err := types.ParseJID(chatJID)
	if err != nil {
		return err
	}
	return c.WA.LeaveGroup(ctx, jid)
}

func (c *Client) mentionsMe(ctx context.Context, mentioned []string) bool {
	own := c.ownJID()
	ownLID := c.WA.Store.GetLID().ToNonAD()
	for _, m := range mentioned {
		jid, err := types.ParseJID(m)
		if err != nil {
			continue
		}
		jid = jid.ToNonAD()
		if jid == own || (!ownLID.IsEmpty() && jid == ownLID) || c.normalize(ctx, jid) == own {
			return true
		}
	}
	return false
}

// MessageInfo is what Message info shows: receipts for a message you sent, or when an
// incoming one arrived and when you read it.
type MessageInfo struct {
	Receipts []store.Receipt
	Received time.Time
	Read     time.Time
}

func (c *Client) MessageInfo(m store.Message) (MessageInfo, error) {
	if m.FromMe {
		rs, err := c.Store.Receipts(m.ChatJID, m.ID)
		return MessageInfo{Receipts: rs}, err
	}
	rec, read, err := c.Store.MessageTimes(m.ChatJID, m.ID)
	return MessageInfo{Received: rec, Read: read}, err
}

// resyncStarsOnce asks WhatsApp once for all starred messages again. Older watui
// lost stars that arrived before their message did (app state comes before history).
func (c *Client) resyncStarsOnce(ctx context.Context) {
	const job = "stars_resync_v2" // v1 ran without events, so it restored nothing
	if done, err := c.Store.Done(job); err != nil || done {
		return
	}
	// a full sync only reports what it finds (each star as an events.Star) with this on
	c.WA.EmitAppStateEventsOnFullSync = true
	err := c.WA.FetchAppState(ctx, appstate.WAPatchRegularHigh, true, false)
	c.WA.EmitAppStateEventsOnFullSync = false
	if err != nil {
		c.log.Warnf("resync stars: %v", err)
		return
	}
	c.check(c.Store.MarkDone(job))
	c.notify()
}
