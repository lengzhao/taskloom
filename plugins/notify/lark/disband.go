package lark

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/notify"
	"github.com/lengzhao/taskloom/runtime/httpx"
)

func (n *Notifier) disbanded(ctx context.Context, tp notify.TaskTopic) (bool, error) {
	c, err := n.d.Store.ProjectChat(ctx, n.c.Tenant, tp.ProjectID)
	if errors.Is(err, fault.ErrNotFound) {
		return false, nil
	}
	return c.ChatID == "", err
}

func (n *Notifier) manageChat(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	v, err := n.d.Viewer.Viewer(ctx, httpx.Credential(r))
	if err != nil {
		httpx.Fail(w, err)
		return
	}
	if v.Tenant != n.c.Tenant || v.Kind != "human" || !v.CanAdmin {
		httpx.Fail(w, az.ErrForbidden)
		return
	}
	c, err := n.d.Store.ProjectChat(ctx, v.Tenant, r.PathValue("id"))
	if err != nil {
		httpx.Fail(w, err)
		return
	}
	if r.Method != http.MethodDelete {
		httpx.Write(w, map[string]string{"ChatID": c.ChatID, "Name": c.Name})
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || r.Header.Get("If-Match") == "" {
		httpx.Fail(w, fault.Input("field_required", "Idempotency-Key / If-Match"))
		return
	}
	if c.ChatID == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Header.Get("If-Match") != `"`+c.ChatID+`"` {
		httpx.Fail(w, fault.ErrConflict)
		return
	}
	log := slog.With("tenant", v.Tenant, "actor", v.Subject, "project", c.ProjectID, "chat", c.ChatID, "key", key)
	log.Info("lark group disband requested")
	tok, err := n.api.tenantToken(ctx)
	if err == nil {
		var out struct {
			Code *int `json:"code"`
		}
		err = n.api.do(ctx, http.MethodDelete, "/open-apis/im/v1/chats/"+url.PathEscape(c.ChatID), tok, nil, &out)
		if err == nil && out.Code == nil {
			err = errors.New("missing Lark response code")
		}
	}
	if err != nil {
		log.Warn("lark group disband failed", "error", err)
		httpx.Reject(w, 502, "disband_failed", "飞书未确认解散，请检查应用权限和群状态")
		return
	}
	c.ChatID, c.Name, c.Members = "", "", nil
	if err = n.d.Store.SaveProjectChat(context.WithoutCancel(ctx), c); err != nil {
		log.Error("group disbanded but save failed", "error", err)
		httpx.Reject(w, 500, "save_failed", "群已解散，但本地记录更新失败")
		return
	}
	log.Info("lark group disbanded")
	w.WriteHeader(http.StatusNoContent)
}
