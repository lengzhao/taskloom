// Package notify is the deduplication store of human notifications: what was
// pushed to whom about which task, and how far each tenant's event stream has
// been handled.
package notify

import (
	"context"
	"time"
)

// Delivery is what was pushed to one person about one task: the role they
// were waited on as, the object that role acts on (the question ID for an
// addressee, the result commit ID for a reviewer, the returned result ID for
// a handler, "" otherwise), and the chat
// message carrying it ("" when known but not pushed: a baseline, their own
// action, or a failed send). A new object in the same role is a new waiting.
// The role "participant" records someone taking part whom the task does not
// wait on: told once if explicitly added, with no message kept.
type Delivery struct{ Tenant, Subject, TaskID, Role, Object, MessageID string }

// ProjectChat is the topic group kept for one project: its chat, its display
// last synced name, and the Subjects already synced into it (sorted).
// An existing row with empty ChatID records a disbanded group. Never recreate it.
type ProjectChat struct {
	Tenant, ProjectID, ChatID, Name string
	Members                         []string
}

// TaskTopic is the topic kept for one task inside its project's chat: the root
// message (the task card) and how far the task has been mirrored into it.
type TaskTopic struct {
	Tenant, TaskID, ProjectID, ChatID, RootMessageID string
	Status                                           string    // the task's status text last seen (see the root card title); a change into done or cancelled is announced once
	Mirrored                                         int64     // highest commit sequence already replied into the topic
	Skipped                                          int       // commits given up on and not yet announced
	RefreshedAt                                      time.Time // last refresh of the root card, or failed attempt (spaces the next one)
	Dirty                                            bool      // changes not yet refreshed (held back by the refresh interval)
	Frozen                                           bool      // Feishu refused updates: the root card is no longer refreshed
}

// ChatOrigin records that a commit was written from a chat message (a reply
// in a task topic, or a quoted reply to a card): the timeline mirror reads it
// to skip that commit, which the chat already shows. Channel is the chat
// ("lark"), MessageID the message there.
type ChatOrigin struct{ Tenant, Channel, TaskID, CommitID, MessageID string }

type Store interface {
	// ClaimOwnerReminder reserves one attempt only while the event is current.
	ClaimOwnerReminder(ctx context.Context, tenant, taskID string, sequence int64) (bool, error)
	Delivery(ctx context.Context, tenant, subject, taskID string) (Delivery, error) // fault.ErrNotFound
	TaskDeliveries(ctx context.Context, tenant, taskID string) ([]Delivery, error)
	DeliveryTasks(ctx context.Context, tenant string) ([]string, error) // distinct task IDs
	SaveDelivery(ctx context.Context, d Delivery) error                 // upsert by (tenant, subject, task)
	DeleteDelivery(ctx context.Context, tenant, subject, taskID string) error
	// NotifyCursor is the last event sequence handled for a tenant; ok is
	// false before the first run.
	NotifyCursor(ctx context.Context, tenant string) (seq int64, ok bool, err error)
	SetNotifyCursor(ctx context.Context, tenant string, seq int64) error
	// TopicsStart is the event sequence a tenant's topics started from,
	// recorded once: a task created after it is mirrored from its first
	// commit, an older one from when its topic opens. ok is false before.
	TopicsStart(ctx context.Context, tenant string) (seq int64, ok bool, err error)
	SetTopicsStart(ctx context.Context, tenant string, seq int64) error
	ProjectChat(ctx context.Context, tenant, projectID string) (ProjectChat, error) // fault.ErrNotFound
	SaveProjectChat(ctx context.Context, c ProjectChat) error                       // upsert by (tenant, project)
	// ProjectChats are all the tenant's project groups, by project ID.
	ProjectChats(ctx context.Context, tenant string) ([]ProjectChat, error)
	TaskTopic(ctx context.Context, tenant, taskID string) (TaskTopic, error) // fault.ErrNotFound
	SaveTaskTopic(ctx context.Context, t TaskTopic) error                    // upsert by (tenant, task)
	// DirtyTopics are the tenant's topics with Dirty && !Frozen, by task ID.
	DirtyTopics(ctx context.Context, tenant string) ([]TaskTopic, error)
	// DeliveryByMessage finds the delivery whose card is messageID (a quoted
	// reply to a card in a direct chat).
	DeliveryByMessage(ctx context.Context, tenant, messageID string) (Delivery, error) // fault.ErrNotFound
	// TaskTopicByRoot finds the topic whose root message is rootMessageID.
	TaskTopicByRoot(ctx context.Context, tenant, rootMessageID string) (TaskTopic, error)                   // fault.ErrNotFound
	SaveChatOrigin(ctx context.Context, o ChatOrigin) error                                                 // upsert by (tenant, task, commit)
	ChatOriginByMessage(ctx context.Context, tenant, taskID, channel, messageID string) (ChatOrigin, error) // fault.ErrNotFound
	ChatOrigin(ctx context.Context, tenant, taskID, commitID string) (ChatOrigin, error)                    // fault.ErrNotFound
}
