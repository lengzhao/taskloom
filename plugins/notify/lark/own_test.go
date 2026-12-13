package lark

import (
	"testing"
	"time"

	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// ownAction judges each role by the fact behind it, never by who wrote last
// alone: the asker, the result's author, the last commit for the owner, and
// for the assignee who assigned and whether someone else wrote since.
func TestOwnAction(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	by := func(author string, at time.Time) commit.Commit { return commit.Commit{Author: author, CreatedAt: at} }
	view := func(role taskview.Actor, commits ...commit.Commit) taskview.View {
		v := taskview.View{Commits: commits}
		v.Viewer, v.NextActor = "me", role
		return v
	}
	asked := func(asker string) taskview.View {
		v := view(taskview.ActorAddressee)
		v.Questions = []taskview.OpenQuestion{{Question: question.Question{ID: "q", Addressee: "me"}, Asker: asker}}
		return v
	}
	result := func(author string) taskview.View {
		v := view(taskview.ActorReviewer)
		v.ResultCommit = &commit.Commit{Author: author}
		return v
	}
	working := func(progress time.Time, commits ...commit.Commit) taskview.View {
		v := view(taskview.ActorAssignee, commits...)
		v.Execution = &execution.Execution{Subject: "me", ProgressAt: progress}
		return v
	}
	for _, c := range []struct {
		name       string
		v          taskview.View
		assignedBy string
		own        bool
	}{
		{"question I asked myself", asked("me"), "", true},
		{"question someone asked me", asked("ann"), "", false},
		{"question for someone else", func() taskview.View {
			v := asked("me")
			v.Questions[0].Addressee = "ann"
			return v
		}(), "", false},
		{"result I wrote", result("me"), "", true},
		{"result someone wrote", result("bot"), "", false},
		{"reviewer without a result", view(taskview.ActorReviewer), "", false},
		{"owner: I wrote last", view(taskview.ActorOwner, by("ann", t0), by("me", t0.Add(time.Minute))), "", true},
		{"owner: handed over to me", view(taskview.ActorOwner, by("me", t0), by("ann", t0.Add(time.Minute))), "", false},
		{"owner: no commits", view(taskview.ActorOwner), "", false},
		{"assigned by someone else", working(t0, by("me", t0)), "ann", false},
		{"assignment of unknown origin", working(t0), "", false},
		{"I assigned myself, nothing written", working(t0), "me", true},
		{"I assigned myself and wrote last", working(t0, by("ann", t0.Add(time.Hour)), by("me", t0.Add(2*time.Hour))), "me", true},
		{"I assigned myself after the last commit", working(t0.Add(time.Hour), by("ann", t0)), "me", true},
		{"someone answered after my progress", working(t0, by("ann", t0.Add(time.Minute))), "me", false},
		{"someone wrote, no execution yet", view(taskview.ActorAssignee, by("ann", t0)), "me", false},
		{"no role", view(""), "me", false},
	} {
		if got := ownAction(c.v, c.assignedBy); got != c.own {
			t.Errorf("%s: own = %v, want %v", c.name, got, c.own)
		}
	}
}

func TestPlanActionDoesNotOfferAssignment(t *testing.T) {
	v := taskview.View{Commits: []commit.Commit{{Author: "me"}}}
	v.Viewer, v.NextActor, v.ForMe = "me", taskview.ActorOwner, true
	v.Position.WaitingOnSubtasks = true
	w := waitOf(v)
	if ownAction(v, "") || w.object != "plan" {
		t.Fatal("plan action suppressed or confused with assignment")
	}
	in := new(Notifier).cardFor(t.Context(), "me", w)
	if !in.Private || in.Head != "等你调整计划" || in.Self != "" || len(in.Agents) != 0 {
		t.Fatal(in)
	}
}
