package taskview

import (
	"context"
	"strconv"

	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/taskview"
)

// ReadResult uses the same task authorization and immutable commit storage as
// Read. No cursor registry or second copy of the result body is maintained.
func (s *Query) ReadResult(ctx context.Context, token, taskID, resultID, cursor string) (taskview.ResultPage, error) {
	out := taskview.ResultPage{TaskID: taskID, ResultID: resultID}
	offset := 0
	if cursor != "" {
		n, e := strconv.Atoi(cursor)
		if e != nil || n < 0 {
			return out, fault.Input(fault.CodeInvalid, "cursor")
		}
		offset = n
	}
	err := s.d.Transactions.View(ctx, func(tx context.Context) error {
		p, e := s.d.Identity.Authenticate(tx, token)
		if e != nil {
			return e
		}
		if e = s.d.Authorization.Check(tx, p, "task.read", taskID); e != nil {
			return e
		}
		t, e := s.d.Tasks.GetTask(tx, p.Tenant, taskID)
		if e != nil {
			return e
		}
		c, e := s.d.Commits.Get(tx, t.Tenant, t.ID, resultID)
		if e != nil {
			return e
		}
		if c.Kind != delivery.KindResult {
			return fault.ErrNotFound
		}
		text := []rune(c.Body)
		if offset > len(text) {
			return fault.Input(fault.CodeInvalid, "cursor")
		}
		end := min(offset+taskview.ResultPageCharacters, len(text))
		out.Text = string(text[offset:end])
		if end < len(text) {
			out.NextCursor = strconv.Itoa(end)
		}
		out.Files, out.Links = c.Files, c.Links
		return nil
	})
	return out, err
}
