package task

import (
	"context"
	"errors"
	"slices"

	"github.com/lengzhao/taskloom/cap/catalog"
	capcommand "github.com/lengzhao/taskloom/cap/command"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/runtime/command"
)

// tags merges add and remove into current. Added tags must exist and be
// active; removing one the task does not carry is no change. The result keeps
// current's order with new tags appended, and at most catalog.MaxTaskTags.
func (s *Service) tags(ctx context.Context, tenant string, current, add, remove []string) ([]string, error) {
	drop := map[string]bool{}
	for _, id := range remove {
		drop[id] = true
	}
	out := []string{}
	seen := map[string]bool{}
	for _, id := range current {
		if !drop[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range add {
		if seen[id] || drop[id] {
			continue
		}
		if _, ok := catalog.BuiltInTag(tenant, id); ok {
			seen[id] = true
			out = append(out, id)
			continue
		}
		t, e := s.d.Catalog.GetTag(ctx, tenant, id)
		if errors.Is(e, fault.ErrNotFound) || id == "" {
			return nil, fault.Input("tag_unknown", "Tags")
		}
		if e != nil {
			return nil, e
		}
		if t.Archived {
			return nil, fault.Input("tag_archived", "Tags")
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) > catalog.MaxTaskTags {
		return nil, fault.Input("too_many_task_tags", "Tags")
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// SetTags adds and removes tags for the task's owner or an administrator.
// Tags only classify: no basis, flow or timeline change, so no execution is
// fenced; the change is audited by the command and announced as task.changed.
func (s *Service) SetTags(ctx context.Context, token, key string, in api.TagChange) error {
	_, e := command.Run(ctx, s.d.Commands, capcommand.Request{Token: token, Key: key, Operation: "task.tag", Resource: in.TaskID}, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		before, e := s.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return nil, e
		}
		tags, e := s.tags(tx, p.Tenant, before.Tags, in.Add, in.Remove)
		if e != nil {
			return nil, e
		}
		if slices.Equal(tags, before.Tags) {
			return nil, nil
		}
		t, e := s.d.Tasks.SetTags(tx, p.Tenant, in.TaskID, tags)
		if e != nil {
			return nil, e
		}
		return nil, s.event(tx, t)
	})
	return e
}
