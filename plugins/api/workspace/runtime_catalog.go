package workspace

import (
	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/runtime/httpx"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Short-lived presence only. Never use this cache to authorize or route work.
type runtimeOwner struct{ tenant, subject string }
type runtimeKey struct {
	owner         runtimeOwner
	host, runtime string
}
type runtimeSnapshot struct {
	Name                          string
	Auto, Heartbeat               bool
	Host, Runtime, State, Default string
	Models, Agents                []string
	Efforts                       map[string][]string
}
type runtimeEntry struct {
	snapshot runtimeSnapshot
	seen     time.Time
	pending  string
}
type runtimeCache struct {
	sync.Mutex
	entries map[runtimeKey]runtimeEntry
}

var capabilityID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+@-]{0,159}$`)

func (s runtimeSnapshot) valid() bool {
	if len(s.Name) > 100 || !capabilityID.MatchString(s.Host) || !capabilityID.MatchString(s.Runtime) || !slices.Contains([]string{"pending", "ready", "error"}, s.State) || len(s.Models) > 256 || len(s.Agents) > 512 || len(s.Efforts) > 256 {
		return false
	}
	if s.Default != "" && !slices.Contains(s.Models, s.Default) {
		return false
	}
	for _, id := range s.Models {
		if !capabilityID.MatchString(id) {
			return false
		}
	}
	for _, id := range s.Agents {
		if id == "" || len(id) > 160 {
			return false
		}
	}
	for id, values := range s.Efforts {
		if !slices.Contains(s.Models, id) || len(values) > 32 {
			return false
		}
		for _, v := range values {
			if !capabilityID.MatchString(v) {
				return false
			}
		}
	}
	return true
}
func (c *runtimeCache) exchange(owner runtimeOwner, now time.Time, update *runtimeSnapshot, query *modelQuery) (any, error) {
	c.Lock()
	defer c.Unlock()
	if c.entries == nil {
		c.entries = make(map[runtimeKey]runtimeEntry)
	}
	list := []runtimeSnapshot{}
	for k, v := range c.entries {
		if now.Sub(v.seen) > 60*time.Second {
			delete(c.entries, k)
			continue
		}
		if k.owner == owner {
			list = append(list, v.snapshot)
		}
	}
	bad := fault.Input(fault.CodeInvalid, "Runtime")
	if update != nil {
		s := *update
		if s.Heartbeat {
			k := runtimeKey{owner, s.Host, s.Runtime}
			v, ok := c.entries[k]
			if !ok {
				return map[string]bool{"Refresh": true}, nil
			}
			v.seen = now
			c.entries[k] = v
			return map[string]string{"Model": v.pending}, nil
		}
		if !s.valid() {
			return nil, bad
		}
		k := runtimeKey{owner, s.Host, s.Runtime}
		v, ok := c.entries[k]
		if !ok && (len(list) >= 64 || len(c.entries) >= 4096) {
			return nil, fault.ErrUnavailable
		}
		if _, done := s.Efforts[v.pending]; done || !slices.Contains(s.Models, v.pending) {
			v.pending = ""
		}
		v.snapshot = s
		v.seen = now
		c.entries[k] = v
		return map[string]string{"Model": v.pending}, nil
	}
	if query != nil {
		k := runtimeKey{owner, query.Host, query.Runtime}
		v, ok := c.entries[k]
		if !ok || v.snapshot.State != "ready" || !slices.Contains(v.snapshot.Models, query.Model) {
			return nil, bad
		}
		if _, known := v.snapshot.Efforts[query.Model]; !known {
			v.pending = query.Model
			c.entries[k] = v
		}
		return map[string]bool{"ok": true}, nil
	}
	// Stable display when several computers offer an adapter with the same ID.
	slices.SortFunc(list, func(a, b runtimeSnapshot) int {
		if a.Runtime != b.Runtime {
			return strings.Compare(a.Runtime, b.Runtime)
		}
		return strings.Compare(a.Host, b.Host)
	})
	return list, nil
}

type modelQuery struct{ Host, Runtime, Model string }

func (m *Module) runtimeCatalog(w http.ResponseWriter, r *http.Request, token string) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	v, err := m.d.Queries.Viewer(r.Context(), token)
	if err != nil {
		return nil, err
	}
	if v.Kind != "human" || v.Subject == "" || v.Tenant == "" {
		return nil, authorization.ErrForbidden
	}
	var update *runtimeSnapshot
	var query *modelQuery
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
		if strings.HasSuffix(r.URL.Path, "/inspect-model") {
			query = new(modelQuery)
			if !httpx.Decode(w, r, query) {
				return nil, errDecoded
			}
		} else {
			update = new(runtimeSnapshot)
			if !httpx.Decode(w, r, update) {
				return nil, errDecoded
			}
		}
	}
	return m.runtimes.exchange(runtimeOwner{v.Tenant, v.Subject}, time.Now(), update, query)
}
