package lark

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/httpapi"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/question"
)

const (
	maxCallbackBody = 64 << 10
	// callbackBudget keeps the reply inside Feishu's three-second window.
	callbackBudget = 2500 * time.Millisecond

	toastDone      = "已完成"
	toastStale     = "这张卡片已失效，请打开任务查看"
	toastChanged   = "任务已变化，请打开查看"
	toastForbidden = "你不能做这个操作"
	toastEmpty     = "请先填写内容"
	toastInput     = "输入有误"
	toastFailed    = "暂时无法处理，请打开任务查看"
	toastNotYours  = "这张卡片是给 %s 的"
)

// Routes serves the card callback. Feishu calls it cross-origin and signs it,
// so the route authenticates the caller itself.
func (n *Notifier) Routes() []httpapi.Route {
	if n.c.CallbackMode == "websocket" {
		return nil
	}
	return []httpapi.Route{{
		Method: "POST", Path: "/integrations/lark/callback", Operation: "notify.lark.callback",
		Handler: http.HandlerFunc(n.serveCallback), External: true,
	}}
}

// callback is the decrypted body: either a url_verification or a schema 2.0
// event; only card.action.trigger is acted on.
type callback struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Header    struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
	} `json:"header"`
	Event struct {
		Operator struct {
			UserID string `json:"user_id"`
			OpenID string `json:"open_id"`
		} `json:"operator"`
		Action struct {
			Value     cbValue        `json:"value"`
			FormValue map[string]any `json:"form_value"`
		} `json:"action"`
		Context struct {
			OpenMessageID string `json:"open_message_id"`
		} `json:"context"`
	} `json:"event"`
}

// action is a card click independent of how it arrived: the HTTP callback
// and the long connection both convert to it before act.
type action struct {
	EventID, OperatorID, OpenMessageID string
	Value                              cbValue
	FormValue                          map[string]any
}

// action converts the callback; the operator is named by idType.
func (cb callback) action(idType string) action {
	op := cb.Event.Operator.UserID
	if idType == "open_id" {
		op = cb.Event.Operator.OpenID
	}
	return action{EventID: cb.Header.EventID, OperatorID: op,
		OpenMessageID: cb.Event.Context.OpenMessageID, Value: cb.Event.Action.Value, FormValue: cb.Event.Action.FormValue}
}

// serveCallback verifies and decrypts the request, then acts as the person who
// clicked. Once the signature holds it always answers 200 with a toast.
func (n *Notifier) serveCallback(w http.ResponseWriter, r *http.Request) {
	raw, readErr := io.ReadAll(io.LimitReader(r.Body, maxCallbackBody+1))
	if readErr != nil || len(raw) > maxCallbackBody {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// Feishu may send the url_verification check unsigned while the callback
	// URL is being registered, so an unsigned request is still decrypted with
	// our Encrypt Key and answered only if it is exactly that check: echoing
	// the challenge writes and grants nothing. A request carrying a signature,
	// and every card action, must pass verify first.
	signature := r.Header.Get("X-Lark-Signature")
	var verifyErr error
	if signature != "" {
		verifyErr = verify(r.Header.Get("X-Lark-Request-Timestamp"), r.Header.Get("X-Lark-Request-Nonce"),
			n.c.EncryptKey, raw, signature, time.Now())
	}
	if verifyErr != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	cb, err := n.open(raw)
	if err != nil || (signature == "" && cb.Type != "url_verification") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case cb.Type == "url_verification":
		reply(w, map[string]string{"challenge": cb.Challenge})
	case cb.Header.EventType == "card.action.trigger":
		ctx, cancel := context.WithTimeout(r.Context(), callbackBudget)
		defer cancel()
		kind, text := n.act(ctx, cb.action(n.c.IDType))
		reply(w, map[string]any{"toast": map[string]string{"type": kind, "content": text}})
	default:
		reply(w, map[string]any{})
	}
}

// open decrypts the {"encrypt": ...} envelope into the callback.
func (n *Notifier) open(raw []byte) (callback, error) {
	var cb callback
	var envelope struct {
		Encrypt string `json:"encrypt"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return cb, err
	}
	plain, err := decrypt(n.c.EncryptKey, envelope.Encrypt)
	if err != nil {
		return cb, err
	}
	return cb, json.Unmarshal(plain, &cb)
}

// act checks the clicker is the card's recipient and runs the button's
// command as them; it returns the toast type and text.
func (n *Notifier) act(ctx context.Context, a action) (string, string) {
	v := a.Value
	if a.OperatorID == "" {
		n.warnNoOperator()
		return "error", toastStale
	}
	if v.T == "" || a.OpenMessageID == "" || a.EventID == "" {
		return "error", toastStale
	}
	subject := n.c.Provider + ":" + a.OperatorID
	d, err := n.d.Store.Delivery(ctx, n.c.Tenant, subject, v.T)
	if errors.Is(err, fault.ErrNotFound) || (err == nil && (d.MessageID == "" || d.MessageID != a.OpenMessageID)) {
		return n.notMine(ctx, v, a.OpenMessageID)
	}
	if err != nil {
		return n.failed(v, err)
	}
	var body string
	switch v.A {
	case "answer":
		// An option button answers with its ready answer; the form with typed text.
		body = cmp.Or(v.O, formText(a.FormValue, "answer"))
	case "reject":
		body = formText(a.FormValue, "reason")
	case "approve", "assign":
	default:
		return "error", toastStale
	}
	if (v.A == "answer" || v.A == "reject") && strings.TrimSpace(body) == "" {
		return "error", toastEmpty
	}
	// Assign pins no object and re-assigning fences the running execution,
	// so a second click (new event_id, new idempotency key) must not run it:
	// it acts only while the task still waits on the person as the card says.
	if v.A == "assign" {
		w, err := n.waitingFor(ctx, subject, v.T)
		if err != nil {
			return n.failed(v, err)
		}
		if !w.waiting() || !w.same(d) {
			return "warning", toastChanged
		}
	}
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if errors.Is(err, fault.ErrNotFound) || errors.Is(err, az.ErrForbidden) {
		return "error", toastForbidden
	}
	if err != nil {
		return n.failed(v, err)
	}
	defer release()
	key := "lark:" + a.EventID
	switch v.A {
	case "answer":
		_, err = n.d.Questions.Answer(ctx, token, key, question.Answer{TaskID: v.T, QuestionID: v.Q, Body: body})
	case "approve":
		_, err = n.d.Reviews.Review(ctx, token, key, acceptance.Decision{TaskID: v.T,
			Verdict: acceptance.Verdict{CommitID: v.C, Outcome: acceptance.OutcomeApproved}})
	case "reject":
		_, err = n.d.Reviews.Review(ctx, token, key, acceptance.Decision{TaskID: v.T,
			Verdict: acceptance.Verdict{CommitID: v.C, Outcome: acceptance.OutcomeRejected, Reason: body}})
	case "assign":
		_, err = n.d.Executions.Assign(ctx, token, key, execution.Assignment{TaskID: v.T, Subject: v.S})
	}
	return n.outcome(v, err)
}

// warnNoOperator logs, at most once a minute, a click that came without the
// operator ID of the configured idType: usually idType does not match the
// login, or the app lacks the permission to see that ID.
func (n *Notifier) warnNoOperator() {
	now := n.now()
	n.opWarnMu.Lock()
	due := n.opWarnAt.IsZero() || now.Sub(n.opWarnAt) >= time.Minute
	if due {
		n.opWarnAt = now
	}
	n.opWarnMu.Unlock()
	if due {
		slog.Default().Warn("lark callback without operator id; check idType and the app's permissions",
			slog.String("idType", n.c.IDType))
	}
}

// notMine answers a click on a card that is not the clicker's: a card in a
// topic another member clicked names its recipient; any other is stale.
func (n *Notifier) notMine(ctx context.Context, v cbValue, messageID string) (string, string) {
	ds, err := n.d.Store.TaskDeliveries(ctx, n.c.Tenant, v.T)
	if err != nil {
		return n.failed(v, err)
	}
	for _, d := range ds {
		if d.MessageID == messageID {
			return "error", fmt.Sprintf(toastNotYours, n.memberName(ctx, d.Subject))
		}
	}
	return "error", toastStale
}

// memberName looks up one subject's display name, falling back to the
// subject without its provider prefix. The callback runs beside Sync, so it
// does not use Sync's name cache.
func (n *Notifier) memberName(ctx context.Context, subject string) string {
	ms, err := n.d.Members.ListActiveMembers(ctx, n.c.Tenant, az.MemberQuery{Subject: subject})
	if err == nil {
		for _, m := range ms {
			if m.Subject == subject && m.Name != "" {
				return m.Name
			}
		}
	}
	return strings.TrimPrefix(subject, n.c.Provider+":")
}

// outcome maps a command result to a toast; internal error text never
// reaches the card.
func (n *Notifier) outcome(v cbValue, err error) (string, string) {
	var coded *fault.Error
	switch {
	case err == nil:
		return "success", toastDone
	case errors.Is(err, fault.ErrConflict), errors.Is(err, fault.ErrNotFound):
		return "warning", toastChanged
	case errors.Is(err, az.ErrForbidden), errors.Is(err, identity.ErrUnauthenticated):
		return "error", toastForbidden
	case errors.Is(err, fault.ErrInput), errors.Is(err, fault.ErrTooLarge):
		if errors.As(err, &coded) && fault.Message(coded.Code) != "" {
			return "error", fault.Message(coded.Code)
		}
		return "error", toastInput
	}
	return n.failed(v, err)
}

func (n *Notifier) failed(v cbValue, err error) (string, string) {
	slog.Default().Warn("lark callback failed", slog.String("action", v.A), slog.String("task", v.T), slog.String("error", err.Error()))
	return "error", toastFailed
}

// formText reads one text input of the submitted form.
func formText(form map[string]any, name string) string {
	s, _ := form[name].(string)
	return s
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
