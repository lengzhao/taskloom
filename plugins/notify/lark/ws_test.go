package lark

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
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
	a, err := actionFromSDK(sdkEvent(), "user_id")
	if err != nil {
		t.Fatal(err)
	}
	if a.EventID != "ev1" || a.OperatorID != "u1" || a.OpenMessageID != "om1" ||
		a.Value != (cbValue{A: "answer", T: "t1", Q: "q1"}) || a.FormValue["answer"] != "好" {
		t.Fatalf("action %+v", a)
	}
	ev := sdkEvent()
	ev.Event.Operator.UserID = nil
	if _, err := actionFromSDK(ev, "user_id"); err == nil {
		t.Fatal("missing user_id accepted")
	}
	if _, err := actionFromSDK(&larkcallback.CardActionTriggerEvent{}, "user_id"); err == nil {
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

// The long connection asks the configured apiBase, not the SDK default host.
func TestRunWSUsesAPIBase(t *testing.T) {
	hit := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hit <- r.URL.Path:
		default:
		}
		_, _ = w.Write([]byte(`{"code":1,"msg":"denied"}`))
	}))
	defer srv.Close()
	n := newTestNotifier(t, srv.URL, stubQueries{}, &memStore{rows: map[string]notify.Delivery{}})
	n.c.CallbackMode = "websocket"
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	_ = n.runWS(ctx)
	select {
	case p := <-hit:
		if !strings.Contains(p, "ws") {
			t.Fatalf("unexpected path %q", p)
		}
	default:
		t.Fatal("connection did not go to apiBase")
	}
}

// countingEvents counts the syncs that reached the event log.
type countingEvents struct {
	quietEvents
	syncs *atomic.Int32
}

func (e countingEvents) EventFloor(ctx context.Context) (int64, error) {
	e.syncs.Add(1)
	return e.quietEvents.EventFloor(ctx)
}

// A long connection that ends by itself is restarted with a doubling backoff
// capped at a minute; Run and polling go on, and Stop still ends both.
func TestRunRestartsWSFailure(t *testing.T) {
	n := newTestNotifier(t, "https://x", stubQueries{}, &memStore{rows: map[string]notify.Delivery{}})
	n.c.CallbackMode = "websocket"
	syncs := &atomic.Int32{}
	n.d.Events = countingEvents{syncs: syncs}
	var mu sync.Mutex
	var waits []time.Duration
	starts := make(chan struct{}, 100)
	n.startWS = func(context.Context) error {
		select {
		case starts <- struct{}{}:
		default:
		}
		return errors.New("boom")
	}
	n.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err()
	}
	done := make(chan error, 1)
	go func() { done <- n.Run(context.Background()) }()
	for range 9 {
		select {
		case <-starts:
		case err := <-done:
			t.Fatalf("run returned on a ws failure: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("ws not restarted")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("run returned on a ws failure: %v", err)
	default:
	}
	if syncs.Load() == 0 {
		t.Fatal("polling stopped")
	}
	if err := n.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return after stop")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		32 * time.Second, time.Minute, time.Minute}
	if len(waits) < len(want) || !reflect.DeepEqual(waits[:len(want)], want) {
		t.Fatalf("backoff %v", waits)
	}
}

func TestAgentOptionFromBothTransports(t *testing.T) {
	ev := sdkEvent()
	ev.Event.Action.Option = "agent:four"
	ev.Event.Action.Value = map[string]any{"a": "delegate_pick", "t": "t1", "b": 2}
	a, err := actionFromSDK(ev, "user_id")
	if err != nil {
		t.Fatal(err)
	}
	var cb callback
	if err = json.Unmarshal([]byte(`{"event":{"action":{"option":"agent:four","value":{"a":"delegate_pick","t":"t1","b":2}}}}`), &cb); err != nil {
		t.Fatal(err)
	}
	b := cb.action("user_id")
	if a.Option != "agent:four" || b.Option != a.Option || a.Value.B != 2 || a.Value != b.Value {
		t.Fatal(a, b)
	}
}
