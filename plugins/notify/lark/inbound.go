package lark

import (
	"context"
	"encoding/json"
	"strings"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/runtime/chat"
)

// ackEmoji is the reaction that marks a reply as recorded.
const ackEmoji = "DONE"

// inboundFromSDK converts a received message into the channel-neutral form;
// ok is false for an event too incomplete to act on. botID is this app's
// open_id ("" when unknown: any bot @ then counts as this app's).
func inboundFromSDK(ev *larkim.P2MessageReceiveV1, idType, botID string) (chat.Inbound, bool) {
	var in chat.Inbound
	if ev == nil || ev.Event == nil || ev.Event.Message == nil || ev.Event.Sender == nil {
		return in, false
	}
	m, s := ev.Event.Message, ev.Event.Sender
	in.MessageID, in.ChatID = str(m.MessageId), str(m.ChatId)
	in.RootID, in.ParentID = str(m.RootId), str(m.ParentId)
	in.Direct = str(m.ChatType) == "p2p"
	in.SenderBot = str(s.SenderType) != "user"
	if s.SenderId != nil {
		in.Sender = str(s.SenderId.UserId)
		if idType == "open_id" {
			in.Sender = str(s.SenderId.OpenId)
		}
	}
	// Placeholders (@_user_1) become the person's name; this app's is dropped.
	names := map[string]string{}
	for _, me := range m.Mentions {
		if me == nil {
			continue
		}
		bot := me.Id != nil && botID != "" && str(me.Id.OpenId) == botID
		if botID == "" {
			bot = str(me.MentionedType) == "bot"
		}
		if bot {
			in.Mentioned = true
			names[str(me.Key)] = ""
			continue
		}
		names[str(me.Key)] = "@" + str(me.Name)
	}
	switch str(m.MessageType) {
	case "text":
		var c struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal([]byte(str(m.Content)), &c)
		in.Kind, in.Text = chat.KindText, replaceMentions(c.Text, names)
	case "post":
		in.Kind, in.Text = chat.KindText, postText(str(m.Content), names)
	case "image":
		in.Kind = chat.KindImage
	case "file", "media", "audio":
		in.Kind = chat.KindFile
	default:
		in.Kind = chat.KindOther
	}
	in.Text = strings.TrimSpace(in.Text)
	return in, in.MessageID != ""
}

// replaceMentions swaps each @ placeholder for its name; this app's @ is
// removed with the space after it.
func replaceMentions(s string, names map[string]string) string {
	for key, name := range names {
		if key == "" {
			continue
		}
		if name == "" {
			s = strings.ReplaceAll(s, key+" ", "")
		}
		s = strings.ReplaceAll(s, key, name)
	}
	return s
}

// postText is a rich-text message as plain text: its title, then each
// paragraph's text, link and @ elements, one paragraph per line.
func postText(content string, names map[string]string) string {
	var p struct {
		Title   string `json:"title"`
		Content [][]struct {
			Tag      string `json:"tag"`
			Text     string `json:"text"`
			UserID   string `json:"user_id"`
			UserName string `json:"user_name"`
		} `json:"content"`
	}
	if json.Unmarshal([]byte(content), &p) != nil {
		return ""
	}
	var lines []string
	if p.Title != "" {
		lines = append(lines, p.Title)
	}
	for _, para := range p.Content {
		var b strings.Builder
		for _, el := range para {
			switch el.Tag {
			case "text", "a", "code_block":
				b.WriteString(el.Text)
			case "at":
				if name, ok := names[el.UserID]; ok {
					b.WriteString(name)
				} else if el.UserName != "" {
					b.WriteString("@" + el.UserName)
				}
			}
		}
		lines = append(lines, strings.TrimSpace(b.String()))
	}
	return strings.Join(lines, "\n")
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// receive hands one received message to the reply handler. botID is looked up
// once; without it any bot @ counts as this app's.
func (n *Notifier) receive(ctx context.Context, ev *larkim.P2MessageReceiveV1) {
	if n.chat.Replies == chat.RepliesOff {
		return
	}
	in, ok := inboundFromSDK(ev, n.c.IDType, n.botID(ctx))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, callbackBudget)
	defer cancel()
	if !in.Direct && in.RootID != "" && in.Kind == chat.KindText && in.Text == "/menu" {
		if n.c.Topics && !in.SenderBot && in.Sender != "" && (in.Mentioned || n.chat.Replies == chat.RepliesAll) {
			if err := n.replyMenu(ctx, in); err != nil && !refused(err) {
				n.warn("topic menu failed", in.RootID, err)
			}
		}
		return
	}
	n.chat.Reply(ctx, in)
}

// replyMenu reads as the sender. Only Sync owns the directory cache and
// notification records, so this reply uses neither.
func (n *Notifier) replyMenu(ctx context.Context, in chat.Inbound) error {
	tp, err := n.d.Store.TaskTopicByRoot(ctx, n.c.Tenant, in.RootID)
	if err != nil || tp.Frozen || tp.ChatID != in.ChatID {
		return err
	}
	subject := n.c.Provider + ":" + in.Sender
	v, err := n.read(ctx, subject, tp.TaskID)
	if err != nil {
		return err
	}
	var body []byte
	if w := waitOf(v); w.waiting() && v.Position.Status == flow.PhaseActive {
		card := n.cardFor(ctx, subject, w)
		card.Mention = n.feishuID(subject)
		card.Menu = &chat.MenuRef{Root: in.RootID, Subject: subject, Role: string(w.role), Object: w.object}
		body = renderCard(card)
	}
	if body == nil {
		name := func(id string) string {
			if id == "" {
				return ""
			}
			return n.memberName(ctx, id)
		}
		body = renderTopicRoot(topicInput{Title: v.Task.Title, Link: n.link(tp.TaskID), Status: topicStatus(v, name), Owner: name(v.Task.Owner), Assignee: name(v.Assignee)})
	}
	_, err = n.api.replyInThread(ctx, in.RootID, "interactive", body)
	return err
}

// botID is this app's open_id, read once; "" until a read succeeds.
func (n *Notifier) botID(ctx context.Context) string {
	n.botMu.Lock()
	defer n.botMu.Unlock()
	if n.bot == "" {
		if id, err := n.api.botOpenID(ctx); err == nil {
			n.bot = id
		} else {
			n.warn("lark bot info failed", "", err)
		}
	}
	return n.bot
}

// port answers a reply in Feishu: a reaction, or one line in the same topic
// (or, in a direct chat, a reply to the message).
type port struct{ api *client }

func (p port) Ack(ctx context.Context, in chat.Inbound) error {
	return p.api.react(context.WithoutCancel(ctx), in.MessageID, ackEmoji)
}

func (p port) Notice(ctx context.Context, in chat.Inbound, text string) error {
	b, _ := json.Marshal(obj{"text": text})
	_, err := p.api.replyTo(context.WithoutCancel(ctx), in.MessageID, "text", b, !in.Direct)
	return err
}
