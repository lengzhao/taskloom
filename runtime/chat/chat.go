// Package chat is what a chat channel (Feishu today, Slack later) does with
// what people send back from it, independent of the channel: a card button
// click runs the button's command as the clicker, and a reply in a task's
// topic (or a quoted reply to a card) becomes a comment or an answer written
// as its sender. It also keeps the timeline mirror from echoing those writes
// back into the chat.
//
// It is not a plugin: a channel plugin builds a Handler from its own Deps and
// converts its events into Click and Inbound.
package chat

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// Value is a card button's payload: A is ask|answer|approve|reject|assign; T the
// task; Q the question; C the result commit; S the subject to assign to; O
// the ready answer an option button answers with. The short JSON names keep
// the payload inside the channel's size limits.
type Value struct {
	Menu *MenuRef `json:"menu,omitempty"`
	A    string   `json:"a"`
	T    string   `json:"t"`
	Q    string   `json:"q,omitempty"`
	C    string   `json:"c,omitempty"`
	S    string   `json:"s,omitempty"`
	O    string   `json:"o,omitempty"`
}

// MenuRef binds an on-demand card to a topic or direct task and the requester's
// pending action without replacing their original notification.
type MenuRef struct {
	Root, Subject, Role, Object string
	DirectTask                  string `json:"direct_task,omitempty"`
}

// Click is one button click, however it arrived. Sender is the clicker's ID
// in the channel; MessageID the card clicked; Form the submitted inputs.
type Click struct {
	EventID, Sender, MessageID string
	Value                      Value
	Form                       map[string]any
}

// Message kinds; only KindText is written to a task.
const (
	KindText  = "text"
	KindFile  = "file"
	KindImage = "image"
	KindOther = "other"
)

// Inbound is one message received from the channel.
type Inbound struct {
	MessageID string // stable across redeliveries: the idempotency key
	Sender    string // the sender's ID in the channel
	SenderBot bool   // sent by a bot or app (this one included): ignored
	ChatID    string
	Direct    bool   // a one-to-one chat with the app
	RootID    string // the topic's root message; "" outside a topic
	ParentID  string // the message this one quotes; "" when none
	Mentioned bool   // the app is @'d
	Text      string // plain text without the app's @
	Kind      string // KindText, KindFile, KindImage or KindOther
}

// Port is what the handler needs from the channel to answer a message.
type Port interface {
	// Ack marks the message as recorded (an emoji reaction).
	Ack(ctx context.Context, in Inbound) error
	// Notice replies one line where the message was sent.
	Notice(ctx context.Context, in Inbound, text string) error
}

// Commenter appends a comment to a task (taskcommand.Commands.Comment).
type Commenter interface {
	Comment(ctx context.Context, credential, idempotencyKey string, value taskcommand.Comment) (taskcommand.Ref, error)
}

// Deps are the facts and commands the handler reads and writes through.
// Comments, Queries and Commits are needed only for replies.
type Deps struct {
	Store      notify.Store
	Vouch      identity.Voucher
	Executions execution.Commands
	Reviews    acceptance.Commands
	Questions  question.Commands
	Comments   Commenter
	Queries    taskview.Queries
	Commits    commit.Reader
}

// Reply modes: which topic replies are written to the task.
const (
	RepliesOff     = "off"
	RepliesMention = "mention"
	RepliesAll     = "all"
)

// Handler acts on what one tenant's people send back from one channel.
type Handler struct {
	// Channel names the chat ("lark"): the idempotency key prefix and the
	// origin record's channel. Provider is the subject prefix of its people;
	// Via is what vouching records as the integration.
	Channel, Tenant, Provider, Via string
	// Replies is RepliesOff, RepliesMention or RepliesAll (topic replies;
	// quoted replies in a direct chat are written unless off).
	Replies string
	D       Deps
	Port    Port
	// Name is a subject's display name (a click on someone else's card names
	// its recipient).
	Name func(ctx context.Context, subject string) string
	// StillWaiting says the task still waits on subject as d records; an
	// assign click acts only then, since assigning pins no object.
	StillWaiting func(ctx context.Context, subject, taskID string, d notify.Delivery) (bool, error)
	// Log is told why a click or reply could not be handled; nil logs to slog.
	Log func(msg string, args ...any)

	// origin serializes writing a commit from a message with recording its
	// origin, against the mirror checking it (see FromChat).
	origin sync.Mutex
}

func (h *Handler) subject(sender string) string { return h.Provider + ":" + sender }

func (h *Handler) warn(msg string, args ...any) {
	if h.Log != nil {
		h.Log(msg, args...)
		return
	}
	slog.Default().Warn(msg, append([]any{slog.String("channel", h.Channel)}, args...)...)
}

// FromChat says the commit was written from a chat message, so the mirror
// must not reply it into the chat again. It waits for a message being written
// to record its origin: a commit the mirror has listed is committed, so its
// writer either recorded the origin already or still holds the lock.
func (h *Handler) FromChat(ctx context.Context, taskID, commitID string) (bool, error) {
	h.origin.Lock()
	defer h.origin.Unlock()
	_, err := h.D.Store.ChatOrigin(ctx, h.Tenant, taskID, commitID)
	if err == nil {
		return true, nil
	}
	if isNotFound(err) {
		return false, nil
	}
	return false, err
}

// memberName falls back to the subject without its provider prefix.
func (h *Handler) name(ctx context.Context, subject string) string {
	if h.Name != nil {
		if n := h.Name(ctx, subject); n != "" {
			return n
		}
	}
	return strings.TrimPrefix(subject, h.Provider+":")
}

// refused is a vouch or read the person may not do.
func refused(err error) bool {
	return isNotFound(err) || isForbidden(err)
}

func isForbidden(err error) bool {
	return errorsIs(err, az.ErrForbidden) || errorsIs(err, identity.ErrUnauthenticated)
}
