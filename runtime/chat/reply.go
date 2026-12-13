package chat

import (
	"context"
	"errors"
	"strings"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// Notices a reply may get back. Only failures and answers are told in words;
// a comment gets the Ack alone.
const (
	NoticeAnswered  = "已作为对问题的回答记录"
	NoticeNotMember = "你还不是 Taskloom 成员，回复没有记录"
	NoticeFile      = "暂不支持附件，请在任务页面上传"
	NoticeQuote     = "请引用要回复的任务卡片"
	NoticeFailed    = "暂时无法记录，请打开任务查看"
	noticePrefix    = "回复没有记录："
)

// Reply records an answer only for a quote of the sender's question card.
// Other topic replies are comments. It
// tells the sender the outcome through the Port. Messages outside a task's
// topic, from bots, or (in mention mode) not @'ing the app are ignored
// without a word.
func (h *Handler) Reply(ctx context.Context, in Inbound) {
	if h.Replies == "" || h.Replies == RepliesOff || in.SenderBot || in.Sender == "" || in.MessageID == "" {
		return
	}
	if !in.Direct && h.Replies == RepliesMention && !in.Mentioned {
		return
	}
	subject := h.subject(in.Sender)
	// A reply to the root is a plain reply in the topic, not a quote.
	quoted := in.ParentID
	if !in.Direct && quoted == in.RootID {
		quoted = ""
	}
	var taskID, questionID string
	if in.Direct {
		if quoted == "" {
			h.notice(ctx, in, NoticeQuote)
			return
		}
		d, err := h.D.Store.DeliveryByMessage(ctx, h.Tenant, quoted)
		if isNotFound(err) || (err == nil && d.Subject != subject) {
			h.notice(ctx, in, NoticeQuote)
			return
		}
		if err != nil {
			h.fail(ctx, in, "", err)
			return
		}
		taskID = d.TaskID
		if d.Role == string(taskview.ActorAddressee) {
			questionID = d.Object
		}
	} else {
		if in.RootID == "" {
			return
		}
		tp, err := h.D.Store.TaskTopicByRoot(ctx, h.Tenant, in.RootID)
		if isNotFound(err) {
			return
		}
		if err != nil {
			h.fail(ctx, in, "", err)
			return
		}
		taskID = tp.TaskID
		if quoted != "" {
			d, err := h.D.Store.DeliveryByMessage(ctx, h.Tenant, quoted)
			if err != nil && !isNotFound(err) {
				h.fail(ctx, in, taskID, err)
				return
			}
			if err == nil && d.Subject == subject && d.TaskID == taskID && d.Role == string(taskview.ActorAddressee) {
				questionID = d.Object
			}
		}
	}
	if in.Kind != KindText {
		h.notice(ctx, in, NoticeFile)
		return
	}
	body := strings.TrimSpace(in.Text)
	if body == "" {
		return // only the app's @: nothing to record
	}
	token, release, err := h.D.Vouch.Vouch(ctx, h.Tenant, subject, h.Via)
	if refused(err) {
		h.notice(ctx, in, NoticeNotMember)
		return
	}
	if err != nil {
		h.fail(ctx, in, taskID, err)
		return
	}
	defer release()
	answered, err := h.write(ctx, token, subject, in, taskID, body, questionID)
	if err != nil {
		h.fail(ctx, in, taskID, err)
		return
	}
	if err := h.Port.Ack(ctx, in); err != nil {
		h.warn("chat ack failed", "task", taskID, "error", err.Error())
	}
	if answered {
		h.notice(ctx, in, NoticeAnswered)
	}
}

// write runs the command and records the commit's origin, holding the origin
// lock so the mirror cannot list the commit before its origin is recorded.
func (h *Handler) write(ctx context.Context, token, subject string, in Inbound, taskID, body, questionID string) (answered bool, err error) {
	h.origin.Lock()
	defer h.origin.Unlock()
	// Reuse the immutable outcome before inspecting questions that the
	// first delivery may have closed (or that may have opened since).
	o, err := h.D.Store.ChatOriginByMessage(ctx, h.Tenant, taskID, h.Channel, in.MessageID)
	switch {
	case err == nil:
		if _, err = h.D.Queries.Read(ctx, token, taskID, taskview.TimelineFilter{Limit: 1}); err != nil {
			return false, err
		}
		c, err := h.D.Commits.Get(ctx, h.Tenant, taskID, o.CommitID)
		if err != nil {
			return false, err
		}
		if c.Author != subject || c.Body != body || (c.Kind != "answer" && c.Kind != "comment") {
			return false, fault.Conflict(fault.CodeIdempotencyKeyReused)
		}
		return false, nil // re-ack the message, without another prose reply
	case !isNotFound(err):
		return false, err
	}
	key := h.Channel + ":msg:" + in.MessageID
	var commitID string
	if questionID != "" {
		ref, err := h.D.Questions.Answer(ctx, token, key, question.Answer{TaskID: taskID, QuestionID: questionID, Body: body})
		if err != nil {
			return false, err
		}
		answered, commitID = true, ref.CommitID
	} else {
		ref, err := h.D.Comments.Comment(ctx, token, key, taskcommand.Comment{TaskID: taskID, Body: body})
		if err != nil {
			return false, err
		}
		commitID = ref.CommitID
	}
	if commitID == "" {
		// Written but not found: the mirror will reply it once more.
		h.warn("chat origin unknown; the reply may be mirrored back", "task", taskID)
		return answered, nil
	}
	if err := h.D.Store.SaveChatOrigin(ctx, notify.ChatOrigin{Tenant: h.Tenant, Channel: h.Channel,
		TaskID: taskID, CommitID: commitID, MessageID: in.MessageID}); err != nil {
		// The command already holds; the mirror will reply it once more.
		h.warn("chat origin not saved; the reply may be mirrored back", "task", taskID, "error", err.Error())
	}
	return answered, nil
}

// fail tells the sender why the reply was not recorded; an internal fault
// is logged and told only as NoticeFailed.
func (h *Handler) fail(ctx context.Context, in Inbound, taskID string, err error) {
	var conflict *fault.Error
	if errors.As(err, &conflict) && conflict.Code == fault.CodeIdempotencyKeyReused {
		// A command receipt can survive interruption or failure before its
		// chat origin was saved, so don't claim either success or failure.
		h.notice(ctx, in, "这条消息可能已经记录，请在任务页面确认。")
		return
	}
	if _, text, ok := explain(err); ok {
		h.notice(ctx, in, noticePrefix+text)
		return
	}
	h.warn("chat reply failed", "task", taskID, "error", err.Error())
	h.notice(ctx, in, NoticeFailed)
}

func (h *Handler) notice(ctx context.Context, in Inbound, text string) {
	if err := h.Port.Notice(ctx, in, text); err != nil {
		h.warn("chat notice failed", "error", err.Error())
	}
}
