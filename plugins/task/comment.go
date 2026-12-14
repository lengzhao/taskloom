package task

import (
	"context"
	"encoding/json"

	capcommand "github.com/lengzhao/taskloom/cap/command"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/identity"
	api "github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/domain/attachment"
	"github.com/lengzhao/taskloom/runtime/command"
)

func (s *Service) Comment(ctx context.Context, token, key string, in api.Comment) (api.Ref, error) {
	var out api.Ref
	b, e := command.Run(ctx, s.d.Commands, capcommand.Request{Token: token, Key: key, Operation: "commit.append", Resource: in.TaskID}, in, func(tx context.Context, p identity.Principal) ([]byte, error) {
		if e := attachment.Check(in.Body, in.Files, in.Links); e != nil {
			return nil, e
		}
		t, e := s.d.Tasks.GetTask(tx, p.Tenant, in.TaskID)
		if e != nil {
			return nil, e
		}
		if in.RefID != "" {
			old, e := s.d.Commits.Get(tx, p.Tenant, t.ID, in.RefID)
			if e != nil {
				return nil, e
			}
			if old.Author != p.ID || old.Kind != "comment" {
				return nil, az.ErrForbidden
			}
		}
		c, e := s.appendCommit(tx, p, t, commit.Commit{Kind: "comment", Body: in.Body, RefID: in.RefID, Files: in.Files, Links: in.Links})
		if e != nil {
			return nil, e
		}
		if e = s.d.Executor.RecordProgress(tx, p, t.Tenant, t.ID); e != nil {
			return nil, e
		}
		if e = s.event(tx, t); e != nil {
			return nil, e
		}
		return json.Marshal(api.Ref{TaskID: t.ID, CommitID: c.ID})
	})
	if e == nil {
		e = json.Unmarshal(b, &out)
	}
	return out, e
}
