package lark

import (
	"context"
	"encoding/json"
	"errors"

	larkdispatcher "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

// actionFromSDK converts a long-connection card event into an action.
func actionFromSDK(ev *larkcallback.CardActionTriggerEvent) (action, error) {
	var a action
	if ev == nil || ev.EventV2Base == nil || ev.EventV2Base.Header == nil || ev.Event == nil ||
		ev.Event.Operator == nil || ev.Event.Operator.UserID == nil || *ev.Event.Operator.UserID == "" ||
		ev.Event.Action == nil || ev.Event.Context == nil {
		return a, errors.New("notify/lark: incomplete card action event")
	}
	raw, err := json.Marshal(ev.Event.Action.Value)
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(raw, &a.Value); err != nil {
		return a, err
	}
	a.EventID, a.OperatorUserID = ev.EventV2Base.Header.EventID, *ev.Event.Operator.UserID
	a.OpenMessageID, a.FormValue = ev.Event.Context.OpenMessageID, ev.Event.Action.FormValue
	return a, nil
}

// runWS receives card actions over the Feishu long connection until ctx is
// cancelled. Start blocks until its workers have exited, so returning means
// the connection is gone. The dispatcher needs no verification token or
// encrypt key: the connection itself is authenticated by the app secret.
func (n *Notifier) runWS(ctx context.Context) error {
	handler := larkdispatcher.NewEventDispatcher("", "").
		OnP2CardActionTrigger(func(ctx context.Context, ev *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
			kind, text := "error", ""
			if a, err := actionFromSDK(ev); err != nil {
				text = toastStale
			} else {
				ctx, cancel := context.WithTimeout(ctx, callbackBudget)
				defer cancel()
				kind, text = n.act(ctx, a)
			}
			return &larkcallback.CardActionTriggerResponse{Toast: &larkcallback.Toast{Type: kind, Content: text}}, nil
		})
	return larkws.NewClient(n.c.AppID, n.c.AppSecret, larkws.WithEventHandler(handler)).Start(ctx)
}
