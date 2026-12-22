package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	larkdispatcher "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkapp "github.com/larksuite/oapi-sdk-go/v3/service/application/v6"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
	"github.com/lengzhao/taskloom/runtime/chat"
)

// errNoOperator is a card action without the operator ID of the configured
// idType.
var errNoOperator = errors.New("notify/lark: card action event without operator id")

// actionFromSDK converts a long-connection card event into an action; the
// operator is named by idType.
func actionFromSDK(ev *larkcallback.CardActionTriggerEvent, idType string) (action, error) {
	var a action
	if ev == nil || ev.EventV2Base == nil || ev.EventV2Base.Header == nil || ev.Event == nil ||
		ev.Event.Operator == nil || ev.Event.Action == nil || ev.Event.Context == nil {
		return a, errors.New("notify/lark: incomplete card action event")
	}
	op := ev.Event.Operator.OpenID
	if idType != "open_id" {
		op = ""
		if ev.Event.Operator.UserID != nil {
			op = *ev.Event.Operator.UserID
		}
	}
	if op == "" {
		return a, errNoOperator
	}
	raw, err := json.Marshal(ev.Event.Action.Value)
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(raw, &a.Value); err != nil {
		return a, err
	}
	a.EventID, a.OperatorID = ev.EventV2Base.Header.EventID, op
	a.Option = ev.Event.Action.Option
	a.OpenMessageID, a.FormValue = ev.Event.Context.OpenMessageID, ev.Event.Action.FormValue
	return a, nil
}

// runWS receives card actions and messages over the Feishu long connection until ctx is
// cancelled. Start blocks until its workers have exited, so returning means
// the connection is gone. The dispatcher needs no verification token or
// encrypt key: the connection itself is authenticated by the app secret.
func (n *Notifier) runWS(ctx context.Context) error {
	handler := larkdispatcher.NewEventDispatcher("", "").
		OnP2CardActionTrigger(func(ctx context.Context, ev *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
			kind, text := "error", ""
			if a, err := actionFromSDK(ev, n.c.IDType); err != nil {
				if errors.Is(err, errNoOperator) {
					n.warnNoOperator()
				}
				text = toastStale
			} else {
				ctx, cancel := context.WithTimeout(ctx, callbackBudget)
				defer cancel()
				kind, text = n.act(ctx, a)
			}
			return &larkcallback.CardActionTriggerResponse{Toast: &larkcallback.Toast{Type: kind, Content: text}}, nil
		}).
		OnP2BotMenuV6(func(ctx context.Context, ev *larkapp.P2BotMenuV6) error {
			n.botMenu(ctx, ev)
			return nil
		}).
		OnP2MessageReceiveV1(func(ctx context.Context, ev *larkim.P2MessageReceiveV1) error {
			n.receive(ctx, ev)
			return nil
		})
	// WithDomain keeps the connection on the same host as the cards (Lark
	// international or a gateway), not the SDK's default open.feishu.cn.
	return larkws.NewClient(n.c.AppID, n.c.AppSecret, larkws.WithEventHandler(handler),
		larkws.WithDomain(n.c.APIBase), larkws.WithLogger(slogBridge{})).Start(ctx)
}

// slogBridge sends the SDK's reconnect and failure logs to Taskloom's logs.
type slogBridge struct{}

func (slogBridge) log(ctx context.Context, level slog.Level, args []interface{}) {
	slog.Default().Log(ctx, level, strings.TrimSpace(fmt.Sprintln(args...)), slog.String("component", "lark ws"))
}
func (b slogBridge) Debug(ctx context.Context, a ...interface{}) { b.log(ctx, slog.LevelDebug, a) }
func (b slogBridge) Info(ctx context.Context, a ...interface{})  { b.log(ctx, slog.LevelInfo, a) }
func (b slogBridge) Warn(ctx context.Context, a ...interface{})  { b.log(ctx, slog.LevelWarn, a) }
func (b slogBridge) Error(ctx context.Context, a ...interface{}) { b.log(ctx, slog.LevelError, a) }

// Both transports deliver the same bot menu event. Keys open read-only cards.
func (n *Notifier) botMenu(ctx context.Context, ev *larkapp.P2BotMenuV6) {
	if n.chat.Replies == chat.RepliesOff || ev == nil || ev.Event == nil || ev.Event.Operator == nil || ev.Event.Operator.OperatorId == nil {
		return
	}
	id := ev.Event.Operator.OperatorId
	sender := str(id.UserId)
	if n.c.IDType == "open_id" {
		sender = str(id.OpenId)
	}
	if sender == "" {
		return
	}
	subject := n.c.Provider + ":" + sender
	ctx, cancel := context.WithTimeout(ctx, callbackBudget)
	defer cancel()
	var body []byte
	key := str(ev.Event.EventKey)
	switch key {
	case "dm_menu":
		body = n.directMenu(subject)
	case "dm_tasks", "dm_ask", "dm_review", "dm_browse":
		req := cbValue{S: subject, A: key}
		var err error
		body, err = n.directView(ctx, req)
		if err != nil {
			body = card("Taskloom", "orange", []any{obj{"tag": "div", "text": text(directReadError(req, err))}})
		}
	default:
		return
	}
	if _, err := n.api.send(ctx, sender, body); err != nil {
		n.warn("bot menu failed", key, err)
	}
}
