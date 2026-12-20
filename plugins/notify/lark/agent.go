package lark

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/security"
	"github.com/lengzhao/taskloom/runtime/chat"
)

const agentHelp = "create 名称 描述（描述对成员可见，换行后可写角色 Prompt）\ndescription 名称 新描述\nprompt 名称 新内容（可换行）\n修改时可用 Agent ID 代替名称。"

func firstWord(text string) (string, string) {
	text = strings.TrimSpace(text)
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		return text[:i], strings.TrimSpace(text[i:])
	}
	return text, ""
}

func (n *Notifier) agentCommand(ctx context.Context, in chat.Inbound) string {
	line, body, _ := strings.Cut(in.Text, "\n")
	action, args := firstWord(line)
	name, value := firstWord(args)
	body = strings.TrimSpace(body)
	switch action {
	case "/agent":
		return agentHelp
	case "create":
		if name == "" || value == "" {
			return agentHelp
		}
	case "description", "prompt":
		value = strings.TrimSpace(value + "\n" + body)
		if name == "" || value == "" {
			return agentHelp
		}
	default:
		return ""
	}
	owner := n.c.Provider + ":" + in.Sender
	key := "lark:agent:" + in.MessageID
	token, release, err := n.d.Vouch.Vouch(ctx, n.c.Tenant, owner, via)
	if err != nil {
		return agentFailure(err)
	}
	defer release()
	if action == "create" {
		id, err := n.d.AgentProfiles.CreateOwnAgentProfile(ctx, token, key, owner, security.AgentProfile{Name: name, Description: value, Prompt: body})
		if err != nil {
			return agentFailure(err)
		}
		return "已为你创建 Agent，ID 为 " + id + "。尚未签发凭证。"
	}
	agents, err := n.d.AgentDirectory.OwnAgents(ctx, token)
	if err != nil {
		return agentFailure(err)
	}
	var id string
	var version int64
	for _, a := range agents {
		if a.Active && (a.Subject == name || strings.EqualFold(a.Name, name)) {
			if id != "" {
				return "名称与其他 Agent ID 冲突，请使用目标 Agent 的唯一名称或 ID。"
			}
			id, version = a.Subject, a.DescriptionVersion
		}
	}
	if id == "" {
		return "未找到你名下已启用的 Agent，请核对名称或 ID。"
	}
	if action == "description" {
		err = n.d.AgentProfiles.SetDescription(ctx, token, key, id, value, version)
		if err == nil {
			return "已更新 " + id + " 的描述。"
		}
	} else {
		role, e := n.d.AgentDirectory.AgentPrompt(ctx, token, id)
		if e != nil {
			return agentFailure(e)
		}
		err = n.d.AgentProfiles.SetPrompt(ctx, token, key, id, value, role.PromptVersion)
		if err == nil {
			return "已更新 " + id + " 的角色 Prompt。"
		}
	}
	return agentFailure(err)
}

func agentFailure(err error) string {
	if refused(err) {
		return "请确认你的飞书账号是有效成员且有权操作此 Agent。"
	}
	var e *fault.Error
	if errors.As(err, &e) {
		switch e.Code {
		case "agent_limit":
			return "已达到启用中的 Agent 数量上限。"
		case "agent_name_taken":
			return "你已有同名 Agent，请换一个名称。"
		case fault.CodeVersionChanged:
			return "内容已变更，请核对后重新发送。"
		case fault.CodeIdempotencyKeyReused:
			return "该消息已处理，未重复修改。"
		case fault.CodeInvalid:
			return "请检查名称（最多 64 字）、描述（最多 500 字）和角色 Prompt（最多 8000 字）。"
		}
	}
	return "暂时无法确认操作结果，请稍后核对。"
}
