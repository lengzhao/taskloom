package lark

import (
	"context"
	"testing"
	"time"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
)

func ptr(s string) *string { return &s }

func sdkEvent() *larkcallback.CardActionTriggerEvent {
	return &larkcallback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{EventID: "ev1"}},
		Event: &larkcallback.CardActionTriggerRequest{
			Operator: &larkcallback.Operator{UserID: ptr("u1")},
			Action: &larkcallback.CallBackAction{
				Value:     map[string]interface{}{"a": "answer", "t": "t1", "q": "q1"},
				FormValue: map[string]interface{}{"answer": "好"},
			},
			Context: &larkcallback.Context{OpenMessageID: "om1"},
		},
	}
}

func TestActionFromSDK(t *testing.T) {
	a, err := actionFromSDK(sdkEvent())
	if err != nil {
		t.Fatal(err)
	}
	if a.EventID != "ev1" || a.OperatorUserID != "u1" || a.OpenMessageID != "om1" ||
		a.Value != (cbValue{A: "answer", T: "t1", Q: "q1"}) || a.FormValue["answer"] != "好" {
		t.Fatalf("action %+v", a)
	}
	ev := sdkEvent()
	ev.Event.Operator.UserID = nil
	if _, err := actionFromSDK(ev); err == nil {
		t.Fatal("missing user_id accepted")
	}
	if _, err := actionFromSDK(&larkcallback.CardActionTriggerEvent{}); err == nil {
		t.Fatal("empty event accepted")
	}
}

func TestWSModeHasNoHTTPRoute(t *testing.T) {
	n := newTestNotifier(t, "https://x", stubQueries{}, &memStore{rows: map[string]notify.Delivery{}})
	if len(n.Routes()) != 1 {
		t.Fatalf("http mode routes %d", len(n.Routes()))
	}
	n.c.CallbackMode = "websocket"
	if len(n.Routes()) != 0 {
		t.Fatalf("websocket mode routes %d", len(n.Routes()))
	}
}

type quietEvents struct{ stubEvents }

func (quietEvents) ReadEvents(context.Context, string, int64, int) ([]record.Event, error) {
	return nil, nil
}

// Stop cancels the long connection and Run returns only after it has exited.
func TestRunStopsWSClient(t *testing.T) {
	n := newTestNotifier(t, "https://x", stubQueries{}, &memStore{rows: map[string]notify.Delivery{}})
	n.c.CallbackMode = "websocket"
	n.d.Events = quietEvents{}
	started, exited := make(chan struct{}), make(chan struct{})
	n.startWS = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		close(exited)
		return ctx.Err()
	}
	ran := make(chan error, 1)
	go func() { ran <- n.Run(context.Background()) }()
	<-started
	if err := n.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return")
	}
	select {
	case <-exited:
	default:
		t.Fatal("run returned before the ws client exited")
	}
}
