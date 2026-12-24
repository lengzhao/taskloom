// Package task adapts the task's own commands to HTTP: listing, reading,
// creating and editing a task, its timeline, participants, project, tags, owner and
// place in the work breakdown. Rules live in the commands; every task write
// answers with the caller's current task view, the same as GET /tasks/{id}.
package task

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/httpapi"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/httpx"
)

type Deps struct {
	Tasks     api.Commands     `json:"tasks"`
	Ownership api.Ownership    `json:"ownership"`
	Views     taskview.Queries `json:"views"`
}
type Module struct{ d Deps }

func init() {
	pluginkit.Register("api/task", func(_ struct{}, d Deps) (*Module, error) {
		if d.Tasks == nil || d.Ownership == nil || d.Views == nil {
			return nil, errors.New("task capabilities required")
		}
		return &Module{d}, nil
	})
}

func (m *Module) Routes() []httpapi.Route {
	h := func(method, path, op string, f func(http.ResponseWriter, *http.Request)) httpapi.Route {
		return httpapi.Route{Method: method, Path: path, Operation: op, Handler: http.HandlerFunc(f)}
	}
	return []httpapi.Route{
		h("GET", "/tasks", "tasks.list", m.list),
		h("POST", "/tasks", "tasks.create", m.create),
		h("GET", "/tasks/{id}", "tasks.get", m.get),
		h("GET", "/tasks/{id}/results/{result}", "results.get", m.result),
		h("PUT", "/tasks/{id}/wait", "task.wait", m.wait),
		h("POST", "/tasks/{id}/assign-initial", "task.assign_initial", m.assignInitial),
		h("POST", "/tasks/{id}/commits", "commits.append", m.comment),
		h("POST", "/tasks/{id}/participants", "participants.set", m.participants),
		h("POST", "/tasks/{id}/tags", "task.tag", m.tags),
		h("POST", "/tasks/{id}/owner", "task.owner", m.owner),
	}
}

func key(r *http.Request) string { return r.Header.Get("Idempotency-Key") }

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := taskview.ListFilter{IDs: q["id"], Query: q.Get("q"), ProjectID: q.Get("project_id")}
	f.Owner, f.Assignee, f.ParentID, f.Status = q.Get("owner"), q.Get("assignee"), q.Get("parent_task_id"), flow.Phase(q.Get("status"))
	if raw := q.Get("unassigned"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			httpx.Fail(w, fault.Input(fault.CodeInvalid, "unassigned"))
			return
		}
		f.Unassigned = &v
	}
	if raw := q.Get("mine"); raw != "" {
		mine, err := strconv.ParseBool(raw)
		if err != nil {
			httpx.Fail(w, fault.Input(fault.CodeInvalid, "mine"))
			return
		}
		f.Mine = mine
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Fail(w, fault.Input(fault.CodeInvalid, "limit"))
			return
		}
		f.Limit = n
	}
	f.Cursor = q.Get("cursor")
	out, next, err := m.d.Views.List(r.Context(), httpx.Credential(r), f)
	if err != nil {
		httpx.Fail(w, err)
		return
	}
	// The body stays a plain array; the next page's cursor travels in a header.
	if next != "" {
		w.Header().Set("X-Next-Cursor", next)
	}
	httpx.Write(w, out)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	filter := taskview.TimelineFilter{}
	q := r.URL.Query()
	if q.Has("before") && q.Has("after") || q.Has("after_task") && (q.Has("before") || q.Has("after")) {
		httpx.Fail(w, fault.Input(fault.CodeInvalid, "after"))
		return
	}
	for _, name := range []string{"before", "after", "after_task"} {
		if q.Has(name) {
			n, err := strconv.ParseInt(q.Get(name), 10, 64)
			if err != nil || n < 0 {
				httpx.Fail(w, fault.Input(fault.CodeInvalid, name))
				return
			}
			if name == "before" {
				filter.Before = n
			} else if name == "after_task" {
				filter.AfterTask = &n
			} else {
				filter.After = &n
			}
		}
	}
	v, err := m.d.Views.Read(r.Context(), httpx.Credential(r), r.PathValue("id"), filter)
	if err != nil {
		httpx.Fail(w, err)
		return
	}
	httpx.Write(w, v)
}

func (m *Module) create(w http.ResponseWriter, r *http.Request) {
	var in api.Create
	if !httpx.Decode(w, r, &in) {
		return
	}
	token := httpx.Credential(r)
	ref, err := m.d.Tasks.Create(r.Context(), token, key(r), in)
	httpx.View(r.Context(), w, m.d.Views, token, ref.TaskID, err)
}

func (m *Module) assignInitial(w http.ResponseWriter, r *http.Request) {
	var in api.InitialAssignment
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.TaskID = r.PathValue("id")
	token := httpx.Credential(r)
	err := m.d.Tasks.AssignInitial(r.Context(), token, key(r), in)
	httpx.View(r.Context(), w, m.d.Views, token, in.TaskID, err)
}

func (m *Module) comment(w http.ResponseWriter, r *http.Request) {
	var in api.Comment
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.TaskID = r.PathValue("id")
	token := httpx.Credential(r)
	_, err := m.d.Tasks.Comment(r.Context(), token, key(r), in)
	httpx.View(r.Context(), w, m.d.Views, token, in.TaskID, err)
}

func (m *Module) participants(w http.ResponseWriter, r *http.Request) {
	var in api.Participation
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.TaskID = r.PathValue("id")
	token := httpx.Credential(r)
	err := m.d.Tasks.SetParticipant(r.Context(), token, key(r), in)
	httpx.View(r.Context(), w, m.d.Views, token, in.TaskID, err)
}

func (m *Module) tags(w http.ResponseWriter, r *http.Request) {
	var in api.TagChange
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.TaskID = r.PathValue("id")
	token := httpx.Credential(r)
	err := m.d.Tasks.SetTags(r.Context(), token, key(r), in)
	httpx.View(r.Context(), w, m.d.Views, token, in.TaskID, err)
}

func (m *Module) owner(w http.ResponseWriter, r *http.Request) {
	var in api.Handover
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.TaskID = r.PathValue("id")
	token := httpx.Credential(r)
	_, err := m.d.Ownership.Handover(r.Context(), token, key(r), in)
	httpx.View(r.Context(), w, m.d.Views, token, in.TaskID, err)
}

func (m *Module) result(w http.ResponseWriter, r *http.Request) {
	out, err := m.d.Views.ReadResult(r.Context(), httpx.Credential(r), r.PathValue("id"), r.PathValue("result"), r.URL.Query().Get("cursor"))
	if err != nil {
		httpx.Fail(w, err)
		return
	}
	httpx.Write(w, out)
}

func (m *Module) wait(w http.ResponseWriter, r *http.Request) {
	var in api.WaitEdit
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.TaskID = r.PathValue("id")
	token := httpx.Credential(r)
	err := m.d.Tasks.Wait(r.Context(), token, key(r), in)
	httpx.View(r.Context(), w, m.d.Views, token, in.TaskID, err)
}
