package workspace

import (
	"strings"
	"testing"
)

// A goal is a task carrying the built-in tag, set from the goals page or the
// task's properties; it is no longer a level derived from subtasks.
func TestAppGoalsAreTagged(t *testing.T) {
	s := string(page)
	for _, want := range []string{"新建目标", "if (asGoal) acceptance.value = 'manual'", "创建并交给 Agent", "renderGoalAudit(main, d, commits", "此前退回意见", "设为目标", "取消目标", "GOAL_TAG='goal'"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(s, "['goal', '目标']") {
		t.Error("goal is still offered as a level")
	}
}

// The embedded workbench offers configured external logins, reports a failed
// one, and never offers a password to an external identity.
func TestAppMentionsExternalLogin(t *testing.T) {
	s := string(page)
	for _, want := range []string{"/session/providers", "login=failed", "session/oauth/", "external(viewer.Subject)", "external(m.Subject)"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// A result has its own address and its body is rendered as Markdown from DOM
// nodes, never from HTML.
func TestAppResultPage(t *testing.T) {
	s := string(page)
	for _, want := range []string{"route('result'", "function resultRoute", "sub === 'result'", "function markdown", "复制链接", "单独打开"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, src := range []string{"js/markdown.js", "js/result.js"} {
		b, err := assets.ReadFile("app/" + src)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "innerHTML") || strings.Contains(string(b), "insertAdjacentHTML") {
			t.Errorf("%s builds HTML from text", src)
		}
	}
}

// The Skill page uploads a zip: preflight first, show its diagnostics, then
// publish, and optionally share the new skill with the space.
func TestAppUploadsSkill(t *testing.T) {
	s := string(page)
	for _, want := range []string{"上传 Skill", "/skills/capabilities/publication-preflight", "'Content-Type': 'application/zip'", "Diagnostics", "Visibility: 'tenant'"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// Agent setup (under 管理) lets owners manage their Agents and shares the
// issued credential view with the administrator page; each Agent links to the
// tasks it handles.
func TestAppManagesOwnAgents(t *testing.T) {
	s := string(page)
	for _, want := range []string{"新建 Agent", "'/agents'", "/credentials/revoke", "作废凭证", "/account/credential", "签发新凭证", "/account/credential/revoke", "moreMenu", "Agent 管理", "执行环境", "凭证管理", "复制 Agent", "/agents/overview", "issuedCredentialView", "你名下还没有 Agent", "nav-agent-setup", "'agent-setup'", "renderAgentSetup", "查看任务", "editDescription(a, description)", "editAgentPrompt(a)", "a.Description || "} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// #/connect issues a credential for a local script (served at GET /connect.sh)
// and hands it only to a plain-http loopback callback; anything else falls
// back to showing it for a paste.
func TestAppConnectsLocalClient(t *testing.T) {
	s := string(page)
	for _, want := range []string{"'connect'", "renderConnect", "LOOPBACK_HOSTS", "'127.0.0.1'", "u.protocol !== 'http:'", "u.pathname !== '/callback'", "sendToCallback", "form.method = 'POST'", "签发并交给本机", "我本人（个人凭证）", "+ 新建 Agent", "taskloom.after-login", "connectSection", "/connect.sh' | sh -s -- --target ", "本机一键接入"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// 我负责的, 我处理的 and 我的 Agent are links to filters of 全部任务, lit by
// their query; the old pages are gone. The inbox shows exactly what the
// sidebar counts, and space settings are for administrators only.
func TestAppListsAreFilterLinks(t *testing.T) {
	s := string(page)
	for _, want := range []string{`href="#/tasks?owner=me"`, `href="#/tasks?assignee=me"`, `href="#/tasks?assignee=agents"`, "data-query=", "function assigneeMatches", "'我的 Agent 处理的'", `id="nav-settings"`, "form[data-dirty]", "{ ok: true }", "'form-more'", "function navEntry", "project.required = true", "handler, projectField", "openProject(null, id =>", "你名下还没有 Agent。"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, gone := range []string{"#/owned", "#/assigned", `href="#/agents"`, "route('agents'", "renderAgents", "'owned'", "'assigned'", "mineBlocked", "'等待子任务', waiting", "name === 'settings'"} {
		if strings.Contains(s, gone) {
			t.Errorf("page still has %q", gone)
		}
	}
}

// Long member pickers (assignee, whom to ask, owner, participants, Agent
// owner) get a find box; the box has no name, so forms never submit it.
func TestAppMemberPickersAreSearchable(t *testing.T) {
	s := string(page)
	for _, want := range []string{"function searchable(select", "查找昵称或 ID", "field(asGoal ? '交给谁推进（可选）' : '处理人（可选）', searchable(assignee))", "field('问谁', searchable(to))", "field('新的负责人', searchable(to))", "field('加入参与者', searchable(input))", "field(text, searchable(input))", "field('Agent 所属用户', searchable(owner))"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}
