package lark

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	larkapp "github.com/larksuite/oapi-sdk-go/v3/service/application/v6"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/httpapi"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/chat"
)

const (
	maxCallbackBody = 64 << 10
	// callbackBudget keeps the reply inside Feishu's three-second window.
	callbackBudget = 2500 * time.Millisecond

	toastDone  = chat.ToastDone
	toastStale = chat.ToastStale
)

// Routes keeps workspace authentication and CSRF protection on group
// management. Only the signed Feishu callback is external.
func (n *Notifier) Routes() []httpapi.Route {
	var routes []httpapi.Route
	if n.c.Topics && n.d.Viewer != nil {
		for _, method := range []string{"GET", "DELETE"} {
			routes = append(routes, httpapi.Route{Method: method, Path: "/admin/lark/projects/{id}/chat", Operation: "notify.lark.chat." + strings.ToLower(method), Handler: http.HandlerFunc(n.manageChat)})
		}
	}
	if n.c.CallbackMode == "websocket" {
		return routes
	}
	return append(routes, httpapi.Route{
		Method: "POST", Path: "/integrations/lark/callback", Operation: "notify.lark.callback",
		Handler: http.HandlerFunc(n.serveCallback), External: true,
	})
}

// callback is the decrypted body: either a url_verification or a schema 2.0
// event for card clicks, bot menu clicks or incoming messages.
type callback struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	plain     []byte // the decrypted body, for events decoded by the SDK's types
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
			Option    string         `json:"option"`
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
	Option                             string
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
	return action{Option: cb.Event.Action.Option, EventID: cb.Header.EventID, OperatorID: op,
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
	case cb.Header.EventType == "application.bot.menu_v6":
		var ev larkapp.P2BotMenuV6
		if json.Unmarshal(cb.plain, &ev) == nil {
			n.botMenu(r.Context(), &ev)
		}
		reply(w, map[string]any{})
	case cb.Header.EventType == "im.message.receive_v1":
		// Handled within the callback budget; if Feishu delivers it again
		// anyway, the message's idempotency key absorbs the repeat.
		var ev larkim.P2MessageReceiveV1
		if json.Unmarshal(cb.plain, &ev) == nil {
			n.receive(r.Context(), &ev)
		}
		reply(w, map[string]any{})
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
	err = json.Unmarshal(plain, &cb)
	cb.plain = plain
	return cb, err
}

// act runs a card click through the channel-neutral handler; a click without
// the operator ID of idType is logged and stale.
func (n *Notifier) act(ctx context.Context, a action) (string, string) {
	if a.OperatorID == "" {
		n.warnNoOperator()
		return "error", toastStale
	}
	switch a.Value.A {
	case "dm_task", "dm_ask", "dm_review", "dm_answer", "dm_browse", "dm_create", "dm_tasks", "dm_agent", "dm_submit", "dm_agent_submit":
		return n.directAction(ctx, a)
	}
	if a.Value.Menu != nil && ((a.Value.Menu.DirectTask == "" && !n.c.Topics) || n.chat.Replies == chat.RepliesOff) {
		return chat.ToastError, toastStale
	}
	if a.Value.A == "show_form" {
		m := a.Value.Menu
		if m == nil || m.Root == "" || a.EventID == "" || a.OpenMessageID == "" {
			return chat.ToastError, toastStale
		}
		if m.Subject != n.c.Provider+":"+a.OperatorID {
			return chat.ToastError, chat.ToastForbidden
		}
		tp, err := n.d.Store.TaskTopicByRoot(ctx, n.c.Tenant, m.Root)
		if err != nil || tp.Frozen || tp.TaskID != a.Value.T {
			return chat.ToastError, toastStale
		}
		v, err := n.read(ctx, m.Subject, tp.TaskID)
		if err != nil {
			return chat.ToastError, chat.ToastForbidden
		}
		body := n.menuForm(ctx, v, *m, "")
		if body == nil {
			return chat.ToastWarning, chat.ToastChanged
		}
		if _, err = n.api.replyInThread(ctx, m.Root, "interactive", body); err != nil {
			return chat.ToastError, chat.ToastFailed
		}
		return chat.ToastSuccess, "已在话题中打开表单"
	}
	if a.Value.A == "delegate_pick" || a.Value.A == "assign_pick" {
		if a.Option == "" {
			a.Option, _ = a.FormValue[a.Value.A].(string)
		}
		if a.Option == "" || a.Value.S != "" {
			return chat.ToastError, toastStale
		}
		a.Value.A = strings.TrimSuffix(a.Value.A, "_pick")
		a.Value.S = a.Option
		// The shared root checks the current assignee's agents in delegate.
		if a.Value.A == "assign" && !n.ownsAgent(ctx, n.c.Provider+":"+a.OperatorID, a.Option) {
			return chat.ToastWarning, chat.ToastChanged
		}
	}
	if a.Value.A == "clear_wait" {
		v := a.Value
		revision, err := strconv.ParseInt(v.C, 10, 64)
		if err != nil || revision < 1 || a.EventID == "" || a.OpenMessageID == "" || !n.c.Topics || n.d.Waits == nil {
			return chat.ToastError, toastStale
		}
		root := a.OpenMessageID
		if v.Menu != nil {
			if v.Menu.Subject != n.c.Provider+":"+a.OperatorID || v.Menu.Root == "" {
				return chat.ToastError, chat.ToastForbidden
			}
			root = v.Menu.Root
		}
		topic, err := n.d.Store.TaskTopicByRoot(ctx, n.c.Tenant, root)
		if err != nil || topic.TaskID != v.T || topic.Frozen {
			return chat.ToastError, toastStale
		}
		token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, n.c.Provider+":"+a.OperatorID, via)
		if err != nil {
			return chat.ToastError, chat.ToastForbidden
		}
		defer release()
		if err := n.d.Waits.Wait(ctx, token, via+":"+a.EventID, taskcommand.WaitEdit{TaskID: v.T, ExpectedVersion: &revision, Clear: true}); err != nil {
			return chat.ToastWarning, chat.ToastChanged
		}
		return chat.ToastSuccess, chat.ToastDone
	}
	if a.Value.A == "delegate" {
		return n.delegate(ctx, a)
	}
	return n.chat.Act(ctx, chat.Click{EventID: a.EventID, Sender: a.OperatorID, MessageID: a.OpenMessageID,
		Value: a.Value, Form: a.FormValue})
}

// Menu actions carry a role and object but no stored delivery ID.
// Recheck the same permissions used to build the panel on each click.
func (n *Notifier) stillWaiting(ctx context.Context, subject, taskID string, d notify.Delivery) (bool, error) {
	if d.MessageID == "" {
		v, err := n.read(ctx, subject, taskID)
		if err != nil {
			return false, notRefused(err)
		}
		for _, w := range menuActions(v) {
			if w.same(d) {
				return true, nil
			}
		}
		return false, nil
	}
	w, err := n.waitingFor(ctx, subject, taskID)
	if err != nil {
		return false, err
	}
	return w.waiting() && w.same(d), nil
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

// memberName looks up one subject's display name, falling back to the
// subject without its provider prefix. The callback runs beside Sync, so it
// does not use Sync's name cache.
func (n *Notifier) memberName(ctx context.Context, subject string) string {
	return n.lookupName(ctx, subject, strings.TrimPrefix(subject, n.c.Provider+":"), true)
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// A shared root has no per-recipient delivery. Verify the stored message,
// then read as the clicker and check their current role and agent membership.
func (n *Notifier) delegate(ctx context.Context, a action) (string, string) {
	v := a.Value
	if !n.c.Topics || a.EventID == "" || a.OpenMessageID == "" || v.T == "" || v.S == "" {
		return chat.ToastError, toastStale
	}
	tp, err := n.d.Store.TaskTopicByRoot(ctx, n.c.Tenant, a.OpenMessageID)
	if err != nil || tp.TaskID != v.T || tp.Frozen {
		return chat.ToastError, toastStale
	}
	subject := n.c.Provider + ":" + a.OperatorID
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, subject, via)
	if err != nil {
		return chat.ToastError, chat.ToastForbidden
	}
	defer release()
	view, err := n.d.Queries.Read(ctx, token, v.T, taskview.TimelineFilter{Limit: 1})
	if err != nil || view.Assignee != subject {
		return chat.ToastError, "仅当前处理人可转交"
	}
	if view.Position.Status != flow.PhaseActive || view.NextActor != taskview.ActorAssignee || !view.ForMe || !view.CanAssign {
		return chat.ToastWarning, chat.ToastChanged
	}
	if !n.ownsAgent(ctx, subject, v.S) {
		return chat.ToastWarning, chat.ToastChanged
	}
	message, _ := a.FormValue["message"].(string)
	_, err = n.d.Executions.Assign(ctx, token, via+":"+a.EventID, execution.Assignment{
		TaskID: v.T, Subject: v.S, Delegate: true, Message: strings.TrimSpace(message),
	})
	if err != nil {
		return chat.ToastError, chat.ToastFailed
	}
	return chat.ToastSuccess, chat.ToastDone
}

func (n *Notifier) ownsAgent(ctx context.Context, subject, target string) bool {
	for _, agent := range n.agentsOf(ctx, subject) {
		if agent.Subject == target {
			return true
		}
	}
	return false
}
