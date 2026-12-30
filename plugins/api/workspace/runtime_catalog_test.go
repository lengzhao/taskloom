package workspace

import (
	"testing"
	"time"
)

func TestRuntimeCatalogIsolationExpiryAndDemand(t *testing.T) {
	var cache runtimeCache
	now := time.Now()
	own := runtimeOwner{"tenant", "user"}
	s := runtimeSnapshot{Host: "host", Runtime: "codex", State: "ready", Models: []string{"small", "large"}}
	publish := func(want string) {
		t.Helper()
		out, err := cache.exchange(own, now, &s, nil)
		if err != nil || out.(map[string]string)["Model"] != want {
			t.Fatal(out, err)
		}
	}
	publish("")
	for _, other := range []runtimeOwner{{"second", "user"}, {"tenant", "second"}} {
		out, _ := cache.exchange(other, now, nil, nil)
		if len(out.([]runtimeSnapshot)) != 0 {
			t.Fatal("cross-account read")
		}
		if _, err := cache.exchange(other, now, nil, &modelQuery{"host", "codex", "large"}); err == nil {
			t.Fatal("cross-account request")
		}
	}
	if _, err := cache.exchange(own, now, nil, &modelQuery{"host", "codex", "unknown"}); err == nil {
		t.Fatal("unknown model")
	}
	if _, err := cache.exchange(own, now, nil, &modelQuery{"host", "codex", "large"}); err != nil {
		t.Fatal(err)
	}
	publish("large")
	s.Efforts = map[string][]string{"large": {"high"}}
	publish("")
	if _, err := cache.exchange(own, now, nil, &modelQuery{"host", "codex", "large"}); err != nil {
		t.Fatal(err)
	}
	publish("")
	s.Host = "second"
	publish("")
	out, _ := cache.exchange(own, now, nil, nil)
	if len(out.([]runtimeSnapshot)) != 2 {
		t.Fatal("hosts collapsed")
	}
	out, _ = cache.exchange(own, now.Add(61*time.Second), nil, nil)
	if len(out.([]runtimeSnapshot)) != 0 {
		t.Fatal("expired presence")
	}
	s.Models = []string{"invalid model"}
	if _, err := cache.exchange(own, now, &s, nil); err == nil {
		t.Fatal("invalid snapshot")
	}
}

func TestRuntimeHeartbeatPreservesCapabilities(t *testing.T) {
	var c runtimeCache
	owner := runtimeOwner{"a", "u"}
	now := time.Now()
	s := runtimeSnapshot{Host: "host", Runtime: "codex", State: "ready", Auto: true, Models: []string{"small"}}
	if _, err := c.exchange(owner, now, &s, nil); err != nil {
		t.Fatal(err)
	}
	beat := runtimeSnapshot{Host: s.Host, Runtime: s.Runtime, Heartbeat: true}
	c.exchange(owner, now.Add(50*time.Second), &beat, nil)
	v, _ := c.exchange(owner, now.Add(70*time.Second), nil, nil)
	list := v.([]runtimeSnapshot)
	if len(list) != 1 || !list[0].Auto || len(list[0].Models) != 1 {
		t.Fatal(v)
	}
	v, _ = c.exchange(owner, now.Add(2*time.Minute), &beat, nil)
	if !v.(map[string]bool)["Refresh"] {
		t.Fatal(v)
	}
}
