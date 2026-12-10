// Package notify is the deduplication store of human notifications: what was
// pushed to whom about which task, and how far each tenant's event stream has
// been handled.
package notify

import "context"

// Delivery is what was pushed to one person about one task: the role they
// were waited on as, the object that role acts on (the question ID for an
// addressee, the result commit ID for a reviewer, "" otherwise), and the chat
// message carrying it ("" when known but not pushed: a baseline, their own
// action, or a failed send). A new object in the same role is a new waiting.
// The role "participant" records someone taking part whom the task does not
// wait on: told once if explicitly added, with no message kept.
type Delivery struct{ Tenant, Subject, TaskID, Role, Object, MessageID string }

type Store interface {
	Delivery(ctx context.Context, tenant, subject, taskID string) (Delivery, error) // fault.ErrNotFound
	TaskDeliveries(ctx context.Context, tenant, taskID string) ([]Delivery, error)
	DeliveryTasks(ctx context.Context, tenant string) ([]string, error) // distinct task IDs
	SaveDelivery(ctx context.Context, d Delivery) error                 // upsert by (tenant, subject, task)
	DeleteDelivery(ctx context.Context, tenant, subject, taskID string) error
	// NotifyCursor is the last event sequence handled for a tenant; ok is
	// false before the first run.
	NotifyCursor(ctx context.Context, tenant string) (seq int64, ok bool, err error)
	SetNotifyCursor(ctx context.Context, tenant string, seq int64) error
}
