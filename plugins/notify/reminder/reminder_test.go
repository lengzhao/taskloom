package reminder

import (
	"context"
	"testing"
	"time"
)

func TestStage(t *testing.T) {
	for _, tt := range []struct{ age, last, next int64 }{
		{-1, 0, 60}, {59, 0, 60}, {60, 60, 360}, {500, 360, 1440}, {1440, 1440, 2880}, {4321, 4320, 5760},
	} {
		last, next := stage(tt.age, []int64{60, 360, 1440}, 1440)
		if last != tt.last || next != tt.next {
			t.Fatalf("%d: got %d, %d", tt.age, last, next)
		}
	}
}
func TestConfigAndStop(t *testing.T) {
	for _, steps := range [][]int64{nil, {0}, {-1}, {2, 1}, {1, 1}} {
		c := Config{Agent: steps, Owner: []int64{1}, Repeat: 1}
		if c.Validate() == nil {
			t.Fatal(steps)
		}
	}
	w := &Worker{done: make(chan struct{})}
	ctx := context.Background()
	if err := w.Sync(ctx, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := w.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
}
