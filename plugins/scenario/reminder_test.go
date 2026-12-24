package scenario_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lengzhao/pluginkit/build"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/changes"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/lifecycle"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/plugins/notify/reminder"
)

func TestInactivityReminder(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	f.open(t, d)
	w, _ := build.GetByID[*reminder.Worker](f.graph, "reminder")
	feed, _ := build.GetByID[changes.Feed](f.graph, "changes")
	start := time.Now()
	read := func(token, cursor string, want int) string {
		t.Helper()
		page, err := feed.Changes(f.ctx, token, cursor)
		if err != nil || len(page.Changes) != want {
			t.Fatalf("want %d: %+v %v", want, page, err)
		}
		for _, c := range page.Changes {
			if c.Kind != record.EventAgentReminder || c.Action != "ready" || c.TaskID != d.Task.ID || !strings.Contains(c.Reason, "分钟") {
				t.Fatal(c)
			}
		}
		return page.Cursor
	}
	syncAt := func(minutes int) {
		t.Helper()
		if err := w.Sync(f.ctx, start.Add(time.Duration(minutes)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	initial := read(f.agent, "", 0)
	syncAt(59)
	read(f.agent, initial, 0)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { errs <- w.Sync(f.ctx, start.Add(time.Hour)) }()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	cursor := read(f.agent, initial, 1)
	read(f.owner, initial, 0)
	db, _ := build.GetByID[lifecycle.Resource](f.graph, "sql")
	if err := db.Close(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Open(f.ctx); err != nil {
		t.Fatal(err)
	}
	syncAt(359)
	read(f.agent, cursor, 0)
	for _, m := range []int{360, 1440, 2880, 4319, 4320, 8640} {
		syncAt(m)
		syncAt(m)
		if m == 2880 || m == 4319 || m == 8640 {
			read(f.agent, cursor, 0)
			continue
		}
		cursor = read(f.agent, cursor, 1)
	}
	read(f.agent, initial, 1) // only the latest pending notice survives replay
	if e := f.comment(f.agent, "progress", d.Task.ID); e != nil {
		t.Fatal(e)
	}
	page, err := feed.Changes(f.ctx, f.agent, initial)
	if err != nil || len(page.Changes) != 1 || page.Changes[0].Kind != record.EventTaskChanged {
		t.Fatalf("stale notices: %+v, %v", page, err)
	}
	cursor = page.Cursor
	syncAt(30)
	read(f.agent, cursor, 0)
	syncAt(61)
	read(f.agent, cursor, 1)
	b := f.named(t, "dependency")
	zero := int64(0)
	if err := f.tasks.Wait(f.ctx, f.agent, "pause", taskcommand.WaitEdit{TaskID: d.Task.ID, Reason: "等验证", Tasks: []string{b.Task.ID}, ExpectedVersion: &zero}); err != nil {
		t.Fatal(err)
	}
	cursor = read(f.agent, "", 0)
	syncAt(3000)
	read(f.agent, cursor, 0)
}
func TestReminderOwnerCard(t *testing.T) {
	f := setupNotify(t)
	u := f.larkUser(t, "lark:u1")
	f.larkAgent(t, "worker", "lark:u1")
	f.sync(t)
	id := f.newTask(t, u, "idle")
	f.assign(t, u, "delegate", id, "worker")
	f.sync(t)
	w, _ := build.GetByID[*reminder.Worker](f.graph, "reminder")
	baseline, _ := f.cursor(t)
	before := len(f.lark.sends())
	for _, hours := range []int{1, 6, 24, 24, 48} {
		if err := w.Sync(f.ctx, time.Now().Add(time.Duration(hours)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		f.sync(t)
		// Replay as if the process died before advancing the Lark cursor.
		if err := f.store.SetNotifyCursor(f.ctx, "t", baseline); err != nil {
			t.Fatal(err)
		}
		f.sync(t)
		sent := f.lark.sends()[before:]
		if len(sent) != hours/24 {
			t.Fatalf("at %d: %+v", hours, sent)
		}
		for _, m := range sent {
			if m.User != "u1" || !strings.Contains(m.Content, "无业务动态") {
				t.Fatal(m)
			}
		}
	}
}

func TestReminderRestoredAfterReactivation(t *testing.T) {
	f := setup(t, nil)
	d := f.create(t)
	f.open(t, d)
	w, _ := build.GetByID[*reminder.Worker](f.graph, "reminder")
	log, _ := build.GetByID[record.EventReader](f.graph, "sql")
	now := time.Now()
	check := func(minutes, want int) {
		t.Helper()
		if err := w.Sync(f.ctx, now.Add(time.Duration(minutes)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		events, err := log.ReadEvents(f.ctx, "t", 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		for _, e := range events {
			if e.Kind == record.EventAgentReminder && e.Resource == d.Task.ID {
				got++
			}
		}
		if got != want {
			t.Fatalf("minute %d: got %d reminders, want %d", minutes, got, want)
		}
	}
	if err := f.deactivate(t, "agent"); err != nil {
		t.Fatal(err)
	}
	check(61, 0)
	if err := f.security.SetMember(f.ctx, f.owner, "restore", az.Member{Tenant: "t", Subject: "agent", Role: "member", Active: true}); err != nil {
		t.Fatal(err)
	}
	check(77, 1)
	check(78, 1)
	check(361, 2)
}

// Each reader pulls the same task event. Only current actors with wake access
// should get a ready action, including when one Agent has several questions.
func (f *fixture) checkReminders(t *testing.T, id string, hours int, want, skip []string) {
	t.Helper()
	feed, _ := build.GetByID[changes.Feed](f.graph, "changes")
	baseline, err := feed.Changes(f.ctx, f.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	w, _ := build.GetByID[*reminder.Worker](f.graph, "reminder")
	if err := w.Sync(f.ctx, time.Now().Add(time.Duration(hours)*time.Hour)); err != nil {
		t.Fatal(err)
	}
	check := func(tokens []string, count int) {
		t.Helper()
		for j, token := range tokens {
			page, err := feed.Changes(f.ctx, token, baseline.Cursor)
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Changes) != count {
				t.Fatalf("want %d for reader %d at %dh: %+v", count, j, hours, page.Changes)
			}
			for _, c := range page.Changes {
				if c.TaskID != id || c.Kind != record.EventAgentReminder || c.Action != "ready" {
					t.Fatal(c)
				}
			}
		}
	}
	check(want, 1)
	check(skip, 0)
}

func TestReminderQuestionActors(t *testing.T) {
	f := setup(t, nil)
	a, b := f.secondAgent(t, "a"), f.secondAgent(t, "b")
	d := f.create(t)
	f.open(t, d)
	id := d.Task.ID
	qs := f.questions()
	var first string
	for i, to := range []string{"b", "a", "a", "owner"} {
		v, err := qs.Ask(f.ctx, f.agent, fmt.Sprint("ask", i), question.Ask{TaskID: id, Body: "?", Addressee: to})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = v.Questions[0].ID
		}
	}
	f.checkReminders(t, id, 24, []string{a, b}, []string{f.agent, f.owner})
	if _, err := qs.Answer(f.ctx, b, "answer", question.Answer{TaskID: id, QuestionID: first, Body: "yes"}); err != nil {
		t.Fatal(err)
	}
	f.checkReminders(t, id, 1, []string{a}, []string{b, f.agent, f.owner})
}

func TestReminderAgentOwnerAndReviewer(t *testing.T) {
	f := setup(t, nil)
	reviewer := f.secondAgent(t, "reviewer")
	d, err := f.tasks.Create(f.ctx, f.owner, "create", taskcommand.Create{ProjectID: "shared", Title: "task", Goal: "goal", Owner: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	id := d.Task.ID
	f.checkReminders(t, id, 1, []string{reviewer}, []string{f.agent, f.owner})
	v := f.open(t, d)
	if _, err = f.results.Submit(f.ctx, f.agent, "deliver", delivery.Submit{TaskID: id, ExecutionID: v.Execution.ID, Body: "done"}); err != nil {
		t.Fatal(err)
	}
	f.checkReminders(t, id, 1, []string{reviewer}, []string{f.agent, f.owner})
	f.checkReminders(t, id, 24, []string{reviewer}, []string{f.agent, f.owner})
	f.checkReminders(t, id, 48, nil, []string{reviewer, f.agent})
	f.checkReminders(t, id, 72, []string{reviewer}, []string{f.agent, f.owner})
	f.checkReminders(t, id, 144, nil, []string{reviewer, f.agent})
}

func TestReminderSkipsUnauthorizedAddressee(t *testing.T) {
	f := setup(t, nil)
	lead := f.human(t, "external")
	project := f.testProject(t, lead, "external-project")
	d, err := f.tasks.Create(f.ctx, lead, "create", taskcommand.Create{ProjectID: project, Title: "task", Goal: "goal"})
	if err != nil {
		t.Fatal(err)
	}
	id := d.Task.ID
	if err = f.security.Create(f.ctx, f.owner, "helper", identity.Principal{Tenant: "t", ID: "helper", Kind: "agent", OwnerID: "external"}); err != nil {
		t.Fatal(err)
	}
	helper := f.credential(t, "helper", "issue-helper")
	for _, to := range []string{"agent", "helper"} {
		if _, err = f.questions().Ask(f.ctx, lead, "ask-"+to, question.Ask{TaskID: id, Body: "?", Addressee: to}); err != nil {
			t.Fatal(err)
		}
	}
	f.checkReminders(t, id, 6, []string{helper}, []string{f.agent, lead})
}
