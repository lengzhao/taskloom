package sql_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/task"
	store "github.com/lengzhao/taskloom/plugins/storage/sql"
)

func open(t *testing.T, path string) *store.Store {
	t.Helper()
	s, err := store.New(store.Config{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}
func TestRollbackAcrossRepositoriesAndNestedFailure(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "store.db"))
	ctx := context.Background()
	err := s.Do(ctx, func(tx context.Context) error {
		if err := s.CreatePrincipal(tx, identity.Principal{Tenant: "t", ID: "u", Kind: "human"}); err != nil {
			return err
		}
		_ = s.Do(tx, func(inner context.Context) error {
			if err := s.AppendEvent(inner, record.Event{Tenant: "t", Kind: "created"}); err != nil {
				return err
			}
			return errors.New("domain failure")
		})
		return nil
	})
	if !errors.Is(err, store.ErrRollback) {
		t.Fatalf("expected rollback-only, got %v", err)
	}
	if _, err = s.Resolve(ctx, "t", "u"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("principal leaked: %v", err)
	}
	es, err := s.ReadEvents(ctx, "t", 0, 100)
	if err != nil || len(es) != 0 {
		t.Fatalf("event leaked: %v %v", es, err)
	}
	if err = s.CreatePrincipal(ctx, identity.Principal{Tenant: "t", ID: "u", Kind: "human"}); !errors.Is(err, store.ErrTransaction) {
		t.Fatalf("unowned write: %v", err)
	}
}
func TestTaskInsertConcurrencyAndDurability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	a := open(t, path)
	b := open(t, path)
	ctx := context.Background()
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, s := range []*store.Store{a, b} {
		wg.Add(1)
		go func(s *store.Store) {
			defer wg.Done()
			results <- s.Do(ctx, func(tx context.Context) error {
				err := s.CreateTask(tx, task.Task{Tenant: "t", ID: "r", BasisVersion: 1})
				if err != nil {
					return err
				}
				return s.AppendEvent(tx, record.Event{Tenant: "t", Kind: "changed", Resource: "r"})
			})
		}(s)
	}
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, fault.ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("success=%d conflicts=%d", success, conflict)
	}
	c := open(t, path)
	es, err := c.ReadEvents(ctx, "t", 0, 100)
	if err != nil || len(es) != 1 {
		t.Fatalf("durable event: %v %v", es, err)
	}
}
func TestEventCursorCannotSkipLateCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	a := open(t, path)
	b := open(t, path)
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	errs := make(chan error, 2)
	go func() {
		errs <- a.Do(ctx, func(tx context.Context) error {
			if err := a.AppendEvent(tx, record.Event{Tenant: "t", Kind: "first"}); err != nil {
				return err
			}
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	go func() {
		errs <- b.Do(ctx, func(tx context.Context) error { return b.AppendEvent(tx, record.Event{Tenant: "t", Kind: "second"}) })
	}()
	close(release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	es, err := a.ReadEvents(ctx, "t", 0, 1)
	if err != nil || len(es) != 1 || es[0].Kind != "first" {
		t.Fatalf("first page %v %v", es, err)
	}
	next, err := a.ReadEvents(ctx, "t", es[0].Sequence, 10)
	if err != nil || len(next) != 1 || next[0].Kind != "second" {
		t.Fatalf("next page %v %v", next, err)
	}
}
func TestConstructionDoesNotOpenDatabase(t *testing.T) {
	s, err := store.New(store.Config{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "missing", "db")})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Open(context.Background()); !errors.Is(err, fault.ErrUnavailable) {
		t.Fatalf("open error: %v", err)
	}
	if err = s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = store.New(store.Config{Driver: "unknown", DSN: "secret"}); err == nil {
		t.Fatal("unknown driver accepted")
	}
}

func TestPrincipalNameMigrationSearchAndRename(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	if err := s.Do(ctx, func(tx context.Context) error {
		if err := s.CreatePrincipal(tx, identity.Principal{Tenant: "t", ID: "zs", Kind: "human", Name: "张三"}); err != nil {
			return err
		}
		if err := s.CreatePrincipal(tx, identity.Principal{Tenant: "t", ID: "bot", Kind: "agent", OwnerID: "zs"}); err != nil {
			return err
		}
		for _, id := range []string{"zs", "bot"} {
			if err := s.SetMember(tx, az.Member{Tenant: "t", Subject: id, Role: "member", Active: true}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rename := func(subject, name string) error {
		return s.Do(ctx, func(tx context.Context) error { return s.RenamePrincipal(tx, "t", subject, name) })
	}
	if p, err := s.Resolve(ctx, "t", "zs"); err != nil || p.Name != "张三" {
		t.Fatalf("resolve = %+v, %v", p, err)
	}
	got, err := s.ListActiveMembers(ctx, "t", az.MemberQuery{Search: "张"})
	if err != nil || len(got) != 1 || got[0].Subject != "zs" || got[0].Name != "张三" {
		t.Fatalf("search by name = %+v, %v", got, err)
	}
	if got, err = s.ListActiveMembers(ctx, "t", az.MemberQuery{Search: "%"}); err != nil || len(got) != 0 {
		t.Fatalf("literal search = %+v, %v", got, err)
	}
	all, err := s.ListMembers(ctx, "t")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Subject == "bot" && m.Name != "" {
			t.Fatalf("unnamed agent = %+v", m)
		}
	}
	if err = rename("bot", "机器人"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Resolve(ctx, "t", "bot"); p.Name != "机器人" {
		t.Fatalf("renamed = %+v", p)
	}
	if err = rename("bot", "机器人"); err != nil {
		t.Fatalf("unchanged name: %v", err)
	}
	if err = rename("nobody", "x"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("rename missing = %v", err)
	}
}

func TestAgentsOfListsOnlyActiveOwnedAgents(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	if err := s.Do(ctx, func(tx context.Context) error {
		for _, p := range []identity.Principal{
			{Tenant: "t", ID: "zs", Kind: "human"},
			{Tenant: "t", ID: "ls", Kind: "human"},
			{Tenant: "t", ID: "b2", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "b1", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "off", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "other", Kind: "agent", OwnerID: "ls"},
			{Tenant: "u", ID: "far", Kind: "agent", OwnerID: "zs"},
		} {
			if err := s.CreatePrincipal(tx, p); err != nil {
				return err
			}
			if err := s.SetMember(tx, az.Member{Tenant: p.Tenant, Subject: p.ID, Role: "member", Active: p.ID != "off"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AgentsOf(ctx, "t", "zs")
	if err != nil || len(got) != 2 || got[0].Subject != "b1" || got[1].Subject != "b2" || got[0].Kind != "agent" || got[0].OwnerID != "zs" {
		t.Fatalf("agents of zs = %v, %v", got, err)
	}
	if got, err = s.AgentsOf(ctx, "t", "b1"); err != nil || len(got) != 0 {
		t.Fatalf("agents of an agent = %v, %v", got, err)
	}
	if got, err = s.AgentsOf(ctx, "t", ""); err != nil || len(got) != 0 {
		t.Fatalf("agents of nobody = %v, %v", got, err)
	}
}

// AgentParticipants keeps AgentsOf's definition and adds taking part in the
// task: an inactive Agent, someone else's, another task's or another tenant's
// participant is left out.
func TestAgentParticipantsJoinsOwnedAgentsWithTheTask(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	if err := s.Do(ctx, func(tx context.Context) error {
		for _, p := range []identity.Principal{
			{Tenant: "t", ID: "zs", Kind: "human"},
			{Tenant: "t", ID: "ls", Kind: "human"},
			{Tenant: "t", ID: "b2", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "b1", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "b3", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "off", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "other", Kind: "agent", OwnerID: "ls"},
			{Tenant: "u", ID: "b1", Kind: "agent", OwnerID: "zs"},
		} {
			if err := s.CreatePrincipal(tx, p); err != nil {
				return err
			}
			if err := s.SetMember(tx, az.Member{Tenant: p.Tenant, Subject: p.ID, Role: "member", Active: p.ID != "off"}); err != nil {
				return err
			}
		}
		for _, r := range []az.Participant{
			{Tenant: "t", TaskID: "k", Subject: "b2"},
			{Tenant: "t", TaskID: "k", Subject: "b1"},
			{Tenant: "t", TaskID: "k", Subject: "off"},
			{Tenant: "t", TaskID: "k", Subject: "other"},
			{Tenant: "t", TaskID: "k", Subject: "ls"},
			{Tenant: "t", TaskID: "j", Subject: "b3"},
			{Tenant: "u", TaskID: "k", Subject: "b1"},
		} {
			if err := s.SetParticipant(tx, r, true); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AgentParticipants(ctx, "t", "k", "zs")
	if err != nil || len(got) != 2 || got[0] != "b1" || got[1] != "b2" {
		t.Fatalf("zs's agents on k = %v, %v", got, err)
	}
	if got, err = s.AgentParticipants(ctx, "t", "k", "ls"); err != nil || len(got) != 1 || got[0] != "other" {
		t.Fatalf("ls's agents on k = %v, %v", got, err)
	}
	if got, err = s.AgentParticipants(ctx, "t", "none", "zs"); err != nil || len(got) != 0 {
		t.Fatalf("agents on an empty task = %v, %v", got, err)
	}
	if got, err = s.AgentParticipants(ctx, "t", "k", ""); err != nil || len(got) != 0 {
		t.Fatalf("agents of nobody = %v, %v", got, err)
	}
}

func TestNotifyDeliveriesAndCursor(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "store.db"))
	ctx := context.Background()
	for _, d := range []notify.Delivery{
		{Tenant: "t", Subject: "u2", TaskID: "a", Role: "owner", MessageID: "m1"},
		{Tenant: "t", Subject: "u1", TaskID: "a", Role: "assignee"},
		{Tenant: "t", Subject: "u1", TaskID: "b", Role: "owner"},
		{Tenant: "x", Subject: "u1", TaskID: "z", Role: "owner"},
	} {
		if err := s.SaveDelivery(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.TaskDeliveries(ctx, "t", "a")
	if err != nil || len(got) != 2 || got[0].Subject != "u1" || got[1].Subject != "u2" {
		t.Fatalf("TaskDeliveries = %v, %v", got, err)
	}
	if err = s.Do(ctx, func(tx context.Context) error {
		return s.SaveDelivery(tx, notify.Delivery{Tenant: "t", Subject: "u1", TaskID: "a", Role: "reviewer", Object: "c7", MessageID: "m2"})
	}); err != nil {
		t.Fatal(err)
	}
	d, err := s.Delivery(ctx, "t", "u1", "a")
	if err != nil || d.Role != "reviewer" || d.Object != "c7" || d.MessageID != "m2" {
		t.Fatalf("Delivery = %v, %v", d, err)
	}
	if tasks, err := s.DeliveryTasks(ctx, "t"); err != nil || len(tasks) != 2 || tasks[0] != "a" || tasks[1] != "b" {
		t.Fatalf("DeliveryTasks = %v, %v", tasks, err)
	}
	if err = s.DeleteDelivery(ctx, "t", "u1", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Delivery(ctx, "t", "u1", "a"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("deleted Delivery err = %v", err)
	}
	if _, err = s.Delivery(ctx, "t", "u1", "z"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("other tenant's task visible: %v", err)
	}
	if seq, ok, err := s.NotifyCursor(ctx, "t"); err != nil || ok || seq != 0 {
		t.Fatalf("fresh cursor = %d %v %v", seq, ok, err)
	}
	if err = s.SetNotifyCursor(ctx, "t", 41); err != nil {
		t.Fatal(err)
	}
	if err = s.SetNotifyCursor(ctx, "t", 42); err != nil {
		t.Fatal(err)
	}
	if seq, ok, err := s.NotifyCursor(ctx, "t"); err != nil || !ok || seq != 42 {
		t.Fatalf("cursor = %d %v %v", seq, ok, err)
	}
	if _, ok, _ := s.NotifyCursor(ctx, "x"); ok {
		t.Fatal("cursor leaked across tenants")
	}
}

func TestNotifyTopicsStart(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "store.db"))
	ctx := context.Background()
	if seq, ok, err := s.TopicsStart(ctx, "t"); err != nil || ok || seq != 0 {
		t.Fatalf("fresh topics start = %d %v %v", seq, ok, err)
	}
	if err := s.SetTopicsStart(ctx, "t", 0); err != nil {
		t.Fatal(err)
	}
	if seq, ok, err := s.TopicsStart(ctx, "t"); err != nil || !ok || seq != 0 {
		t.Fatalf("topics start = %d %v %v", seq, ok, err)
	}
	if err := s.SetNotifyCursor(ctx, "t", 9); err != nil {
		t.Fatal(err)
	}
	if seq, ok, err := s.TopicsStart(ctx, "t"); err != nil || !ok || seq != 0 {
		t.Fatalf("topics start after cursor move = %d %v %v", seq, ok, err)
	}
	if _, ok, _ := s.TopicsStart(ctx, "x"); ok {
		t.Fatal("topics start leaked across tenants")
	}
}

func TestNotifyProjectChatAndTaskTopic(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "store.db"))
	ctx := context.Background()
	if _, err := s.ProjectChat(ctx, "t", "p1"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("missing ProjectChat err = %v", err)
	}
	if _, err := s.TaskTopic(ctx, "t", "a"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("missing TaskTopic err = %v", err)
	}
	chat := notify.ProjectChat{Tenant: "t", ProjectID: "p1", ChatID: "oc_1", Name: "P1", Members: []string{"u1", "u2"}}
	if err := s.SaveProjectChat(ctx, chat); err != nil {
		t.Fatal(err)
	}
	got, err := s.ProjectChat(ctx, "t", "p1")
	if err != nil || !reflect.DeepEqual(got, chat) {
		t.Fatalf("ProjectChat = %+v, %v", got, err)
	}
	chat.ChatID, chat.Members = "oc_2", []string{"u1"}
	if err = s.SaveProjectChat(ctx, chat); err != nil {
		t.Fatal(err)
	}
	if got, err = s.ProjectChat(ctx, "t", "p1"); err != nil || got.ChatID != "oc_2" || len(got.Members) != 1 {
		t.Fatalf("overwritten ProjectChat = %+v, %v", got, err)
	}
	if err = s.SaveProjectChat(ctx, notify.ProjectChat{Tenant: "t", ProjectID: "p2", ChatID: "oc_3"}); err != nil {
		t.Fatal(err)
	}
	if got, err = s.ProjectChat(ctx, "t", "p2"); err != nil || len(got.Members) != 0 {
		t.Fatalf("empty-members ProjectChat = %+v, %v", got, err)
	}
	if err = s.SaveProjectChat(ctx, notify.ProjectChat{Tenant: "x", ProjectID: "p9", ChatID: "oc_9"}); err != nil {
		t.Fatal(err)
	}
	all, err := s.ProjectChats(ctx, "t")
	if err != nil || len(all) != 2 || all[0].ProjectID != "p1" || all[0].ChatID != "oc_2" || len(all[0].Members) != 1 || all[1].ProjectID != "p2" {
		t.Fatalf("ProjectChats = %+v, %v", all, err)
	}
	disbanded := notify.ProjectChat{Tenant: "t", ProjectID: "p1"}
	if err = s.SaveProjectChat(ctx, disbanded); err != nil {
		t.Fatal(err)
	}
	if got, err = s.ProjectChat(ctx, "t", "p1"); err != nil || !reflect.DeepEqual(got, disbanded) {
		t.Fatalf("disbanded binding = %+v, %v", got, err)
	}

	at := time.Unix(1_700_000_000, 0)
	topic := notify.TaskTopic{Tenant: "t", TaskID: "a", ProjectID: "p1", ChatID: "oc_2", RootMessageID: "om_1", Status: "已完成", Mirrored: 7, Skipped: 2, RefreshedAt: at, Dirty: true}
	if err = s.SaveTaskTopic(ctx, topic); err != nil {
		t.Fatal(err)
	}
	gt, err := s.TaskTopic(ctx, "t", "a")
	if err != nil || !gt.RefreshedAt.Equal(at) || gt.Mirrored != 7 || gt.Skipped != 2 || !gt.Dirty || gt.Frozen || gt.RootMessageID != "om_1" || gt.Status != "已完成" {
		t.Fatalf("TaskTopic = %+v, %v", gt, err)
	}
	for _, x := range []notify.TaskTopic{
		{Tenant: "t", TaskID: "c", Dirty: true},
		{Tenant: "t", TaskID: "b", Dirty: true},
		{Tenant: "t", TaskID: "d", Dirty: true, Frozen: true},
		{Tenant: "t", TaskID: "e"},
		{Tenant: "x", TaskID: "z", Dirty: true},
	} {
		if err = s.SaveTaskTopic(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	topic.Mirrored, topic.Dirty = 9, false
	if err = s.SaveTaskTopic(ctx, topic); err != nil {
		t.Fatal(err)
	}
	if gt, err = s.TaskTopic(ctx, "t", "a"); err != nil || gt.Mirrored != 9 || gt.Dirty {
		t.Fatalf("overwritten TaskTopic = %+v, %v", gt, err)
	}
	topic.Dirty = true
	if err = s.SaveTaskTopic(ctx, topic); err != nil {
		t.Fatal(err)
	}
	dirty, err := s.DirtyTopics(ctx, "t")
	ids := []string{}
	for _, d := range dirty {
		ids = append(ids, d.TaskID)
	}
	if err != nil || !reflect.DeepEqual(ids, []string{"a", "b", "c"}) {
		t.Fatalf("DirtyTopics = %v, %v", ids, err)
	}
}

func TestListOwnedAgentsIncludesInactive(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	if err := s.Do(ctx, func(tx context.Context) error {
		for _, p := range []identity.Principal{
			{Tenant: "t", ID: "zs", Kind: "human"},
			{Tenant: "t", ID: "ls", Kind: "human"},
			{Tenant: "t", ID: "b2", Kind: "agent", OwnerID: "zs", Name: "二号"},
			{Tenant: "t", ID: "b1", Kind: "agent", OwnerID: "zs"},
			{Tenant: "t", ID: "b3", Kind: "agent", OwnerID: "ls"},
			{Tenant: "u", ID: "far", Kind: "agent", OwnerID: "zs"},
		} {
			if err := s.CreatePrincipal(tx, p); err != nil {
				return err
			}
			if err := s.SetMember(tx, az.Member{Tenant: p.Tenant, Subject: p.ID, Role: "member", Active: p.ID != "b2"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListOwnedAgents(ctx, "t", "zs")
	want := []az.DirectoryMember{
		{Subject: "b1", Kind: "agent", OwnerID: "zs", Role: "member", Active: true},
		{Subject: "b2", Name: "二号", Kind: "agent", OwnerID: "zs", Role: "member", Active: false},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("owned agents = %+v, %v", got, err)
	}
	if got, err = s.ListOwnedAgents(ctx, "t", ""); err != nil || len(got) != 0 {
		t.Fatalf("owned by nobody = %+v, %v", got, err)
	}
}

func TestRevokeSubjectIssuedKeepsSessions(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "t.db"))
	if err := s.Do(ctx, func(tx context.Context) error {
		for _, id := range []string{"zs", "ls"} {
			p := identity.Principal{Tenant: "t", ID: id, Kind: "human"}
			if err := s.CreatePrincipal(tx, p); err != nil {
				return err
			}
			for _, c := range []identity.Credential{
				{ID: id + "-issued", Digest: id + "-d1", Principal: p, ExpiresAt: time.Now().Add(time.Hour)},
				{ID: id + "-session", Digest: id + "-d2", Principal: p, ExpiresAt: time.Now().Add(time.Hour), Session: true},
			} {
				if err := s.SaveCredential(tx, c); err != nil {
					return err
				}
			}
		}
		return s.RevokeSubjectIssued(tx, "t", "zs")
	}); err != nil {
		t.Fatal(err)
	}
	for digest, revoked := range map[string]bool{"zs-d1": true, "zs-d2": false, "ls-d1": false, "ls-d2": false} {
		c, err := s.FindCredential(ctx, digest)
		if err != nil || c.Revoked != revoked {
			t.Fatalf("%s revoked = %v, %v; want %v", digest, c.Revoked, err, revoked)
		}
	}
}

func TestNotifyTopicByRootAndChatOrigin(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "store.db"))
	ctx := context.Background()
	if _, err := s.TaskTopicByRoot(ctx, "t", "om_1"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("missing TaskTopicByRoot err = %v", err)
	}
	for _, tp := range []notify.TaskTopic{
		{Tenant: "t", TaskID: "a", ChatID: "oc_1", RootMessageID: "om_1"},
		{Tenant: "x", TaskID: "b", ChatID: "oc_2", RootMessageID: "om_2"},
	} {
		if err := s.SaveTaskTopic(ctx, tp); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.TaskTopicByRoot(ctx, "t", "om_1"); err != nil || got.TaskID != "a" {
		t.Fatalf("TaskTopicByRoot = %+v, %v", got, err)
	}
	if _, err := s.TaskTopicByRoot(ctx, "t", "om_2"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("other tenant's root err = %v", err)
	}
	if _, err := s.DeliveryByMessage(ctx, "t", ""); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("empty message DeliveryByMessage err = %v", err)
	}
	if err := s.SaveDelivery(ctx, notify.Delivery{Tenant: "t", Subject: "u1", TaskID: "a", Role: "addressee", Object: "q1", MessageID: "om_card"}); err != nil {
		t.Fatal(err)
	}
	if d, err := s.DeliveryByMessage(ctx, "t", "om_card"); err != nil || d.Subject != "u1" || d.Object != "q1" {
		t.Fatalf("DeliveryByMessage = %+v, %v", d, err)
	}
	if _, err := s.DeliveryByMessage(ctx, "x", "om_card"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("other tenant's card err = %v", err)
	}
	if _, err := s.ChatOrigin(ctx, "t", "a", "c1"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("missing ChatOrigin err = %v", err)
	}
	o := notify.ChatOrigin{Tenant: "t", Channel: "lark", TaskID: "a", CommitID: "c1", MessageID: "om_9"}
	if err := s.SaveChatOrigin(ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveChatOrigin(ctx, o); err != nil {
		t.Fatalf("repeat SaveChatOrigin: %v", err)
	}
	if got, err := s.ChatOrigin(ctx, "t", "a", "c1"); err != nil || got != o {
		t.Fatalf("ChatOrigin = %+v, %v", got, err)
	}
	if got, err := s.ChatOriginByMessage(ctx, o.Tenant, o.TaskID, o.Channel, o.MessageID); err != nil || got != o {
		t.Fatalf("origin by message = %+v, %v", got, err)
	}
	for _, scope := range [][4]string{
		{"other-tenant", o.TaskID, o.Channel, o.MessageID},
		{o.Tenant, "other-task", o.Channel, o.MessageID},
		{o.Tenant, o.TaskID, "other-channel", o.MessageID},
		{o.Tenant, o.TaskID, o.Channel, "other-message"},
	} {
		if _, err := s.ChatOriginByMessage(ctx, scope[0], scope[1], scope[2], scope[3]); !errors.Is(err, fault.ErrNotFound) {
			t.Fatalf("unexpected lookup for %v: %v", scope, err)
		}
	}
	if _, err := s.ChatOrigin(ctx, "t", "b", "c1"); !errors.Is(err, fault.ErrNotFound) {
		t.Fatalf("other task's origin err = %v", err)
	}
}
