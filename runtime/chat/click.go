package chat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// Toast kinds and texts a click is answered with.
const (
	ToastSuccess = "success"
	ToastWarning = "warning"
	ToastError   = "error"

	ToastDone      = "已完成"
	ToastStale     = "这张卡片已失效，请打开任务查看"
	ToastChanged   = "任务已变化，请打开查看"
	ToastForbidden = "你不能做这个操作"
	ToastEmpty     = "请先填写内容"
	ToastInput     = "输入有误"
	ToastFailed    = "暂时无法处理，请打开任务查看"
	ToastNotYours  = "这张卡片是给 %s 的"
)

// Act checks the clicker is the card's recipient and runs the button's
// command as them; it returns the toast kind and text. A click without
// sender, event or card is stale.
func (h *Handler) Act(ctx context.Context, a Click) (string, string) {
	v := a.Value
	if a.Sender == "" || v.T == "" || a.MessageID == "" || a.EventID == "" {
		return ToastError, ToastStale
	}
	subject := h.subject(a.Sender)
	var d notify.Delivery
	if menu := v.Menu; menu != nil {
		if menu.Subject != subject {
			return ToastError, ToastForbidden
		}
		if menu.DirectTask != "" {
			if menu.Root != "" || menu.DirectTask != v.T {
				return ToastError, ToastStale
			}
			switch v.A {
			case "ask":
				if menu.Role != "" || menu.Object != "" {
					return ToastError, ToastStale
				}
			case "approve", "reject":
				if menu.Role != string(taskview.ActorReviewer) || v.C == "" || menu.Object != v.C {
					return ToastError, ToastStale
				}
			case "answer":
				if menu.Role != string(taskview.ActorAddressee) || v.Q == "" || menu.Object != v.Q {
					return ToastError, ToastStale
				}
			default:
				return ToastError, ToastStale
			}
		} else {
			if menu.Root == "" {
				return ToastError, ToastForbidden
			}
			topic, err := h.D.Store.TaskTopicByRoot(ctx, h.Tenant, menu.Root)
			if err != nil || topic.Frozen || topic.TaskID != v.T {
				return ToastError, ToastStale
			}
		}
		d = notify.Delivery{Role: menu.Role, Object: menu.Object}
	} else {
		var err error
		d, err = h.D.Store.Delivery(ctx, h.Tenant, subject, v.T)
		if isNotFound(err) || (err == nil && (d.MessageID == "" || d.MessageID != a.MessageID)) {
			return h.notMine(ctx, v, a.MessageID)
		}
		if err != nil {
			return h.failed(v, err)
		}
	}
	var body, to string
	switch v.A {
	case "ask":
		if v.Menu == nil {
			return ToastError, ToastStale
		}
		to = strings.TrimSpace(formText(a.Form, "addressee"))
		body = strings.TrimSpace(formText(a.Form, "question"))
		if to == "" || body == "" {
			return ToastError, ToastEmpty
		}
		if to == subject {
			return ToastError, ToastInput
		}
	case "answer":
		// An option button answers with its ready answer; the form with typed text.
		body = cmp.Or(v.O, formText(a.Form, "answer"))
	case "reject":
		body = formText(a.Form, "reason")
	case "approve", "assign":
	default:
		return ToastError, ToastStale
	}
	if (v.A == "answer" || v.A == "reject") && strings.TrimSpace(body) == "" {
		return ToastError, ToastEmpty
	}
	// Assign pins no object and re-assigning fences the running execution,
	// so a second click (new event, new idempotency key) must not run it:
	// it acts only while the task still waits on the person as the card says.
	// Asking creates a new question, independent of the current pending action.
	// Ask rechecks task access, active phase and addressee in its transaction.
	if v.A == "assign" || (v.Menu != nil && v.A != "ask") {
		ok, err := h.StillWaiting(ctx, subject, v.T, d)
		if err != nil {
			return h.failed(v, err)
		}
		if !ok {
			return ToastWarning, ToastChanged
		}
	}
	token, release, err := h.D.Vouch.Vouch(ctx, h.Tenant, subject, h.Via)
	if refused(err) {
		return ToastError, ToastForbidden
	}
	if err != nil {
		return h.failed(v, err)
	}
	defer release()
	key := h.Channel + ":" + a.EventID
	switch v.A {
	case "ask":
		_, err = h.D.Questions.Ask(ctx, token, key, question.Ask{TaskID: v.T, Addressee: to, Body: body})
	case "answer":
		_, err = h.D.Questions.Answer(ctx, token, key, question.Answer{TaskID: v.T, QuestionID: v.Q, Body: body})
	case "approve":
		_, err = h.D.Reviews.Review(ctx, token, key, acceptance.Decision{TaskID: v.T,
			Verdict: acceptance.Verdict{CommitID: v.C, Outcome: acceptance.OutcomeApproved}})
	case "reject":
		_, err = h.D.Reviews.Review(ctx, token, key, acceptance.Decision{TaskID: v.T,
			Verdict: acceptance.Verdict{CommitID: v.C, Outcome: acceptance.OutcomeRejected, Reason: body}})
	case "assign":
		in := execution.Assignment{TaskID: v.T, Subject: v.S}
		if d.Role == string(taskview.ActorAssignee) {
			in.Delegate = true
			in.Message = strings.TrimSpace(formText(a.Form, "message"))
		}
		_, err = h.D.Executions.Assign(ctx, token, key, in)
	}
	return h.outcome(v, err)
}

// notMine answers a click on a card that is not the clicker's: a card in a
// topic another member clicked names its recipient; any other is stale.
func (h *Handler) notMine(ctx context.Context, v Value, messageID string) (string, string) {
	ds, err := h.D.Store.TaskDeliveries(ctx, h.Tenant, v.T)
	if err != nil {
		return h.failed(v, err)
	}
	for _, d := range ds {
		if d.MessageID == messageID {
			return ToastError, fmt.Sprintf(ToastNotYours, h.name(ctx, d.Subject))
		}
	}
	return ToastError, ToastStale
}

// outcome maps a command result to a toast; internal error text never
// reaches the card.
func (h *Handler) outcome(v Value, err error) (string, string) {
	if err == nil {
		return ToastSuccess, ToastDone
	}
	if kind, text, ok := explain(err); ok {
		return kind, text
	}
	return h.failed(v, err)
}

// explain maps a command error a person can act on to a toast kind and text;
// ok is false for an internal fault.
func explain(err error) (kind, text string, ok bool) {
	var coded *fault.Error
	switch {
	case errors.Is(err, fault.ErrConflict), errors.Is(err, fault.ErrNotFound):
		return ToastWarning, ToastChanged, true
	case isForbidden(err):
		return ToastError, ToastForbidden, true
	case errors.Is(err, fault.ErrInput), errors.Is(err, fault.ErrTooLarge):
		if errors.As(err, &coded) && fault.Message(coded.Code) != "" {
			return ToastError, fault.Message(coded.Code), true
		}
		return ToastError, ToastInput, true
	}
	return "", "", false
}

func (h *Handler) failed(v Value, err error) (string, string) {
	h.warn("chat click failed", "action", v.A, "task", v.T, "error", err.Error())
	return ToastError, ToastFailed
}

// formText reads one text input of the submitted form.
func formText(form map[string]any, name string) string {
	s, _ := form[name].(string)
	return s
}

func isNotFound(err error) bool       { return errors.Is(err, fault.ErrNotFound) }
func errorsIs(err, target error) bool { return errors.Is(err, target) }
