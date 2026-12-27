package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lengzhao/taskloom/cap/acceptance"
	az "github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/commit"
	"github.com/lengzhao/taskloom/cap/delivery"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	capfile "github.com/lengzhao/taskloom/cap/file"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/domain/attachment"
)

// call carries the request credential, the MCP session and the JSON-RPC
// request id used to derive idempotency keys: a client resending the same
// request reuses one key, while a new call with the same text, such as a
// repeated progress report, is a new write.
type call struct {
	token, session string
	// operationKey is a modern request business key, independent of its RPC id.
	operationKey string
	request      json.RawMessage
	// baseURL is the API root the caller reached, for links it can follow.
	baseURL string
}

func (c call) key(parts ...any) string {
	if c.operationKey != "" {
		credential := sha256.Sum256([]byte(c.token))
		raw, _ := json.Marshal([]any{"modern", hex.EncodeToString(credential[:]), c.operationKey})
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:16])
	}
	scope := c.session
	if scope == "" {
		sum := sha256.Sum256([]byte(c.token))
		scope = hex.EncodeToString(sum[:])
	}
	raw, _ := json.Marshal(append([]any{scope, c.request}, parts...))
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:16])
}

// basis pins the task and, after a claim, its execution.
type basis struct {
	TaskID string `json:"t"`

	ExecutionID string `json:"e,omitempty"`
}

func (b basis) token() string {
	raw, _ := json.Marshal(b)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func parseBasis(taskID, token string) (basis, error) {
	var b basis
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil || json.Unmarshal(raw, &b) != nil || b.TaskID == "" {
		return b, invalid("basis 无效：请使用 read_task 返回的 basis 原样传入")
	}
	if b.TaskID != taskID {
		return b, invalid("basis 属于另一个任务：请对该任务重新 read_task")
	}
	return b, nil
}

// Only an explicit claim replaces the execution ID.
func (b basis) next(r flow.Ref) basis {
	n := basis{TaskID: b.TaskID, ExecutionID: b.ExecutionID}
	if r.ExecutionID != "" {
		n.ExecutionID = r.ExecutionID
	}
	return n
}

type invalid string

func (e invalid) Error() string { return string(e) }

// explain turns an error into guidance the model can act on: the stable code
// first, so the model can branch on it, then what to do.
func explain(err error) string {
	var bad invalid
	if errors.As(err, &bad) {
		return string(bad)
	}
	var coded *fault.Error
	code := ""
	if errors.As(err, &coded) {
		code = coded.Code
	}
	hint := ""
	switch {
	case code == "project_name_taken":
		hint = "先用 list_projects 核对同名项目及成员，确认适合共享后再复用。"
	case code == fault.CodeRequired && coded.Field == "ProjectID":
		hint = "需要 project_id。先用 list_projects 匹配可归入的项目，没有合适项目时用 create_project 新建。"
	case errors.Is(err, identity.ErrUnauthenticated):
		code, hint = "unauthenticated", "凭证无效或已过期：请联系管理员重新签发 Agent 业务凭证。"
	case errors.Is(err, az.ErrForbidden):
		hint = "无权执行：该操作不属于你，或任务未分配给你。用 read_task 查看 blocked 原因。"
	case errors.Is(err, fault.ErrNotFound):
		hint = "任务或记录不存在，或你无权查看。"
	case errors.Is(err, fault.ErrConflict):
		hint = "任务已变化，当前状态不允许：先 read_task 获取最新 basis 和 blocked 原因再决定。"
	case errors.Is(err, fault.ErrTooLarge):
		hint = "内容超过大小上限。"
	case errors.Is(err, fault.ErrInput):
		hint = "输入无效，检查参数后重试。"
	default:
		return "[internal] 服务暂时不可用，可稍后重试。"
	}
	if code == "" {
		return hint
	}
	text := "[" + code + "] "
	if m := fault.Message(code); m != "" {
		text += m + "。"
	}
	if coded != nil && coded.Field != "" {
		text += "字段：" + coded.Field + "。"
	}
	return text + hint
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// prop describes one tool argument; typ is a JSON Schema type.
func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

var (
	filesProp = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": attachment.MaxFiles,
		"description": "可选：要附上的 file_id 列表（upload_file 返回或 read_task 的 files 中列出）"}
	linksProp = map[string]any{"type": "array", "maxItems": attachment.MaxLinks, "description": "可选：要附上的链接；只保存链接，不保存页面内容",
		"items": map[string]any{"type": "object", "required": []string{"url"}, "additionalProperties": false, "properties": map[string]any{
			"url": prop("string", "http 或 https 地址"), "title": prop("string", "可选：链接标题")}}}
)

func schema(required []string, props map[string]any) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

const (
	descTask  = "任务 ID"
	descBasis = "read_task（或上一次写操作）返回的 basis，原样传入"
)

func toolList() []tool {
	str := func(desc string) map[string]any { return prop("string", desc) }
	task, basis := str(descTask), str(descBasis)
	return []tool{
		{"inbox", "列出当前等你处理的任务（下一步在等你），含当前步骤和等待原因（如验收未通过等待重新提交）。任务较多时分页：返回 next_cursor 时，把它作为 cursor 取下一页。", schema(nil, map[string]any{"cursor": str("可选：上一页返回的 next_cursor")})},
		{"create_project", "先用 list_projects 查找可归入的未归档项目。没有合适项目时新建，由你的所属人负责，你自动加入。返回 project_id 用于 create_task。", schema([]string{"name"}, map[string]any{"name": str("项目名称"), "description": str("用途说明（可选）")})},
		{"list_projects", "列出当前空间项目、负责人、成员与归档标记。目录可见不代表可读项目内所有任务。", schema(nil, nil)},
		{"find_tasks", "按项目、关键词、状态、负责人、处理人、父任务或未分配状态组合查找可读任务，至少传一项。包含已完成和已取消的任务。返回 next_cursor 时保留筛选条件并传 cursor 续读。", schema(nil, map[string]any{"owner": str("负责人 ID"), "assignee": str("处理人 ID"), "parent_task_id": str("只查该父任务的直接子任务"), "status": map[string]any{"type": "string", "enum": []string{"active", "completed", "cancelled"}}, "unassigned": map[string]any{"type": "boolean", "description": "true 仅未分配，false 仅已分配"}, "project_id": str("项目 ID，见 list_projects"), "query": str("关键词，每个词均须在标题或期望结果中出现"), "cursor": str("上一页返回的 next_cursor")})},
		{"read_task", "读取任务：项目、期望结果、验收标准与方式、状态、下一步等谁、你能做哪些操作及不能做的原因、待回答问题、当前结果和最近时间线，并返回写操作所需的 basis。时间线只含最近 " + strconv.Itoa(timelineLimit) + " 条；返回 earlier_before 时，把它作为 before 读更早的记录；用 after 传入已读 sequence 增量读取，有 next_after 时继续读取。任务动态 task_sequence 从 1 连续编号，按 after_task 补读，返回 next_after_task 时继续。三个游标互斥。", schema([]string{"task_id"}, map[string]any{"task_id": task, "after_task": str("已读的任务内连续序号，0 从头读取"), "before": str("可选：上次返回的 earlier_before，读取更早的时间线"), "after": str("可选：已读的 sequence（0 从头开始）；返回 next_after 时继续传入，读取后续时间线")})},
		{"read_result", "按结果编号完整读取正式结果。read_task 的 current_result 只提供预览；引用时使用 result_id。返回 next_cursor 时原样传入 cursor 续读，直到不再返回。", schema([]string{"task_id", "result_id"}, map[string]any{"task_id": task, "result_id": str("正式结果编号"), "cursor": str("可选：上页返回的 next_cursor")})},
		{"list_people", "查找空间内的有效成员（用户与 Agent，description 为可选的能力及适用场景，仅供选人），用于 ask 的 to 或 create_task 的 owner/assignee。按 ID 或昵称片段搜索（name 为昵称，未设置时为空），按 subject 排序分页：返回 next 时，把它作为 after 取下一页。", schema(nil, map[string]any{"query": str("可选：ID 或昵称中包含的文字"), "kind": map[string]any{"type": "string", "enum": []string{"human", "agent"}, "description": "可选：只列用户或只列 Agent"}, "after": str("可选：上一页返回的 next")})},
		{"cancel_task", "不可逆地取消可管理的活跃任务，撤销当前执行写资格。先 read_task 确认 can.cancel_task 和任务内容。取消不保证外部工具已停止。原因将写入任务时间线。", schema([]string{"task_id", "basis", "reason"}, map[string]any{"task_id": task, "basis": basis, "reason": str("必填，说明取消原因")})},
		{"start_work", "认领并开始执行任务。", schema([]string{"task_id", "basis"}, map[string]any{"task_id": task, "basis": basis})},
		{"wait", "设置或整体替换等待条件，成功后结束本轮。先 read_task 获取 wait_version。验收人等待或解除等待时还须传 current_result.result_id。所有依赖完成或任一取消后重新判断。设置时 tasks 必须含 1–100 个任务 ID。需要答复请用 ask。clear=true 解除等待。", schema([]string{"task_id", "wait_version"}, map[string]any{"task_id": task, "result_id": str("仅验收阶段必填，当前待验收结果 ID"), "wait_version": prop("integer", "read_task 返回的 wait_version"), "tasks": map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "uniqueItems": true, "items": str("可读取的依赖任务 ID")}, "reason": str("可选的依赖说明"), "clear": prop("boolean", "解除等待时为 true，不传原因和任务")})},
		{"post_message", "在任务时间线留言：汇报进度、回复人的引导，可附文件和链接。留言会更新你的最近进展时间，但不算交付结果。text、files、links 至少一项。", schema([]string{"task_id"}, map[string]any{"task_id": task, "text": str("留言内容"), "files": filesProp, "links": linksProp})},
		{"ask", "提问或请求协助（说明问题、为何卡住）。需要对方做选择时，用 options 给出 2-" + strconv.Itoa(question.MaxOptions) + " 个可直接作答的选项，并用 recommended 标出你推荐的一项（在 question 里简述推荐理由），对方点一下即可回答，也可以自由回答。默认问任务负责人；需要别人协助时用 to 指定空间内任一有效成员（用 list_people 查找）；对方不在任务中时会自动加为参与者。问题未回答前任务不能完成；回答会出现在 read_task 的时间线中。", schema([]string{"task_id", "basis", "question"}, map[string]any{"task_id": task, "basis": basis, "question": str("问题内容"),
			"options":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "maxLength": question.MaxOptionRunes}, "minItems": question.MinOptions, "maxItems": question.MaxOptions, "description": "可选但建议：互不相同的候选答案，每项不超过 " + strconv.Itoa(question.MaxOptionRunes) + " 字，被提问人可直接点选"},
			"recommended": str("可选但建议：你推荐的选项，须与 options 中某一项完全相同"),
			"to":          str("可选：被提问人的 ID（list_people 返回的 subject）；留空为负责人")})},
		{"answer_question", "回答别人向你提的问题（read_task 的 open_questions 中 for_you 为 true 的那条）。问题带 options 时可直接用其中一项作答，也可自由回答。", schema([]string{"task_id", "question_id", "text"}, map[string]any{"task_id": task, "question_id": str("问题 ID（open_questions 中的 id）"), "text": str("回答内容")})},
		{"close_question", "关闭你提的、已不再需要回答的问题（open_questions 中 asked_by 为你的那条），须写明理由；关闭后它不再阻止任务完成。", schema([]string{"task_id", "question_id", "reason"}, map[string]any{"task_id": task, "question_id": str("问题 ID（open_questions 中的 id）"), "reason": str("为什么不再需要回答")})},
		{"submit_result", "明确提交正式结果（交付物），可带文件和链接。需要已认领执行；再次提交会替换当前结果。result、files、links 至少一项。", schema([]string{"task_id", "basis"}, map[string]any{"task_id": task, "basis": basis, "result": str("结果正文"), "files": filesProp, "links": linksProp})},
		{"review_result", "仅当前验收人（默认负责人，或本次受托的 Agent）可验收。先 read_task 核对当前交付，预览截断时用 read_result 读全文。对照验收标准决定通过或退回，交付更新后须重新确认。", schema([]string{"task_id", "result_id", "outcome"}, map[string]any{"task_id": task, "result_id": str("已核对的 current_result.result_id"), "outcome": map[string]any{"type": "string", "enum": []string{acceptance.OutcomeApproved, acceptance.OutcomeRejected}, "description": "approved 通过，rejected 退回"}, "reason": str("退回时必填，说明需要修改的内容")})},
		{"create_task", "新建任务。先用 list_projects 匹配可归入的项目，没有合适项目时用 create_project 创建。不带 parent_task_id 时是顶层任务：负责人默认是你的所属人，也可以用 owner 指定空间内任一有效成员（人或 Agent，见 list_people）。带 parent_task_id 时，把你正在执行的那个任务拆出子任务交给别人并行处理：需要你持有它当前有效的执行（已 start_work），负责人默认是该任务的负责人；父任务要等这个子任务完成或取消才能提交结果，你的执行仍然有效，可以继续做自己的部分。新任务默认不需要负责人验收（提交有效结果即完成），需要验收时 acceptance 填 manual。可以用 assignee 同时指定处理人（可以是你自己），能指定谁由部署配置决定：指定 Agent 后它仍须 start_work 认领，指定人则对方立即开始；不指定时可根据 read_task 的 can.assign_task 后续分配，或交给负责人安排。可以用 tags 从空间标签中选分类（见 list_tags）。你不是负责人时会成为参与者，可以用 read_task 查看进度。", schema([]string{"title", "goal"}, map[string]any{"title": str("任务标题"), "project_id": str("顶层任务必填，省略时子任务沿用父任务的项目"), "parent_task_id": str("可选：你正在执行的任务 ID，填了就建为它的子任务，默认归入父任务项目；留空则建顶层任务"), "goal": str("期望结果：要达成什么（必填）"), "criteria": str("可选：验收标准"), "owner": str("可选：负责人 ID（人或 Agent）；留空时顶层任务为你的所属人，子任务为父任务负责人"), "acceptance": map[string]any{"type": "string", "enum": []string{"manual", "none"}, "description": "可选：manual 表示结果须负责人验收；默认 none"}, "assignee": str("可选：处理人 ID（用户或 Agent，可以是你自己）"), "tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：标签名称列表（list_tags 列出的 name），最多 10 个；只能在创建时选"}})},
		{"list_tags", "列出空间的标签（名称和说明），用于 create_task 的 tags。标签由管理员维护，只用于分类和筛选，不影响流程。标签「目标」是内置的：带上它表示这个任务是一个目标。", schema(nil, map[string]any{})},
		{"assign_task", "首次指定未分配任务的处理人。先看 read_task 的 can.assign_task 和 assignment_scope（self 仅自己，any 任一有效成员）。已分配请用 reassign。", schema([]string{"task_id", "to"}, map[string]any{"task_id": task, "to": str("处理人 subject，见 list_people")})},
		{"reassign", "把任务改派给别人（用户或 Agent），例如任务不适合你或需要别人接手。你是当前处理人，或当前这次分配是你做的时可用；改派后原执行立即失效，接手的 Agent 须 start_work 认领，接手的人立即开始。", schema([]string{"task_id", "to"}, map[string]any{"task_id": task, "to": str("新处理人的 ID（list_people 返回的 subject）")})},
		{"upload_file", "把一个文件上传到任务，返回 file_id，供 submit_result 或 post_message 的 files 引用；只上传不会出现在时间线中。text 与 content_base64 二选一。经本工具上传的内容上限约 700KB，更大的文件用 HTTP POST /v1/tasks/{id}/files 上传（同一凭证）。", schema([]string{"task_id", "name"}, map[string]any{"task_id": task, "name": str("文件名，如 report.md"), "text": str("文本文件的内容（UTF-8）"), "content_base64": str("二进制文件内容的 base64"), "media_type": str("可选：如 text/markdown、image/png；留空按文件名推断")})},
		{"read_file", "读取任务中的一个文件（read_task 的 files 中列出）。UTF-8 文本直接返回内容，其他文件返回 base64；超过 512KB 时只返回元数据和 HTTP 下载路径。", schema([]string{"task_id", "file_id"}, map[string]any{"task_id": task, "file_id": str("文件 ID")})},
	}
}

// arguments are a tool call's JSON arguments. String fields read as text;
// required, files and links keep their JSON types.
type arguments map[string]any

func (a arguments) str(name string) string {
	s, _ := a[name].(string)
	return s
}

// check rejects a value whose JSON type the schema does not allow, so a
// model learns the shape instead of having its value silently dropped.
func (a arguments) check() error {
	for name, v := range a {
		if v == nil {
			continue
		}
		switch name {
		case "wait_version":
			if _, ok := v.(float64); !ok {
				return invalid("wait_version 须为整数")
			}
		case "unassigned", "clear":
			if _, ok := v.(bool); !ok {
				return invalid("unassigned 须为布尔值")
			}
		case "required":
			return invalid("不再支持 required，所有活跃子任务都会阻塞父任务提交")
		case "tasks", "files", "links", "tags", "options":
			if _, ok := v.([]any); !ok {
				return invalid("参数 " + name + " 须为数组")
			}
		default:
			if _, ok := v.(string); !ok {
				return invalid("参数 " + name + " 须为字符串")
			}
		}
	}
	return nil
}

func required(args arguments, names ...string) error {
	for _, n := range names {
		if strings.TrimSpace(args.str(n)) == "" {
			return invalid("缺少参数 " + n)
		}
	}
	return nil
}

func pretty(v any) string {
	raw, _ := json.MarshalIndent(v, "", "  ")
	return string(raw)
}

func (m *Module) call(ctx context.Context, c call, name string, rawArgs json.RawMessage) (string, error) {
	args := arguments{}
	if len(rawArgs) > 0 && string(rawArgs) != "null" {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return "", invalid("参数必须是 JSON 对象")
		}
	}
	if err := args.check(); err != nil {
		return "", err
	}
	switch name {
	case "inbox":
		all, next, err := m.d.Views.List(ctx, c.token, taskview.ListFilter{Mine: true, Limit: inboxPage, Cursor: args.str("cursor")})
		if err != nil {
			return "", err
		}
		// An Agent's inbox is work it can do now; blocked tasks are read when it wants them.
		items := []map[string]any{}
		for _, x := range all {
			if x.ForMe {
				items = append(items, map[string]any{"task_id": x.Task.ID, "title": x.Task.Title, "next_actor": x.NextActor, "step": x.Position.State, "waiting": x.Position.Waiting})
			}
		}
		if next != "" {
			return pretty(map[string]any{"tasks": items, "next_cursor": next}), nil
		}
		if len(items) == 0 {
			return "当前没有等你处理的任务。", nil
		}
		return pretty(items), nil
	case "create_project":
		if err := required(args, "name"); err != nil {
			return "", err
		}
		id, err := m.d.Projects.SaveProject(ctx, c.token, c.key(name, args), catalog.ProjectEdit{Name: strings.TrimSpace(args.str("name")), Description: args.str("description")})
		if err != nil {
			return "", err
		}
		return pretty(map[string]any{"project_id": id}), nil
	case "list_projects":
		projects, err := m.d.Projects.Projects(ctx, c.token)
		if err != nil {
			return "", err
		}
		items := make([]map[string]any, 0, len(projects))
		for _, p := range projects {
			items = append(items, map[string]any{"project_id": p.ID, "name": p.Name, "description": p.Description, "owner": p.Owner, "members": append([]string{}, p.Members...), "archived": p.Archived})
		}
		return pretty(map[string]any{"projects": items}), nil
	case "find_tasks":
		project := strings.TrimSpace(args.str("project_id"))
		query := strings.TrimSpace(args.str("query"))
		f := taskview.ListFilter{ProjectID: project, Query: query, Limit: findPage, Cursor: args.str("cursor"), Owner: strings.TrimSpace(args.str("owner")), Assignee: strings.TrimSpace(args.str("assignee")), ParentID: strings.TrimSpace(args.str("parent_task_id")), Status: flow.Phase(args.str("status"))}
		if v, ok := args["unassigned"].(bool); ok {
			f.Unassigned = &v
		}
		if project == "" && query == "" && f.Status == "" && f.Owner == "" && f.Assignee == "" && f.ParentID == "" && f.Unassigned == nil {
			return "", invalid("请提供 query、project_id 或其他筛选条件")
		}
		found, next, err := m.d.Views.List(ctx, c.token, f)
		if err != nil {
			return "", err
		}
		items := []map[string]any{}
		for _, x := range found {
			items = append(items, map[string]any{"task_id": x.Task.ID, "title": x.Task.Title, "step": x.Position.State, "waiting": x.Position.Waiting, "next_actor": x.NextActor, "updated_at": x.UpdatedAt, "owner": x.Task.Owner, "parent_task_id": x.Task.ParentID, "project_id": x.Task.ProjectID, "assignee": x.Assignee, "status": x.Position.Status, "needs_claim": x.NeedsClaim, "waiting_on_subtasks": x.Position.WaitingOnSubtasks})
		}
		if next != "" {
			return pretty(map[string]any{"tasks": items, "next_cursor": next}), nil
		}
		if len(items) == 0 {
			if project != "" {
				return "该项目中没有符合条件的可读任务。", nil
			}
			if query == "" {
				return "没有符合条件的可读任务。", nil
			}
			return "没有找到标题或期望结果包含这些词的任务。", nil
		}
		return pretty(items), nil
	case "list_people":
		page, err := m.d.People.People(ctx, c.token, az.MemberQuery{Search: args.str("query"), Kind: args.str("kind"), After: args.str("after")})
		if err != nil {
			return "", err
		}
		members := []map[string]string{}
		for _, x := range page.Items {
			item := map[string]string{"subject": x.Subject, "name": x.Name, "kind": x.Kind}
			item["description"] = x.Description
			if x.Kind == "agent" {
				item["owner_id"] = x.OwnerID
			}
			members = append(members, item)
		}
		out := map[string]any{"people": members}
		if page.Next != "" {
			out["next"] = page.Next
		}
		return pretty(out), nil
	case "review_result":
		if err := required(args, "task_id", "result_id", "outcome"); err != nil {
			return "", err
		}
		in := acceptance.Decision{TaskID: args.str("task_id"), Verdict: acceptance.Verdict{
			CommitID: args.str("result_id"), Outcome: args.str("outcome"), Reason: args.str("reason"),
		}}
		if _, err := m.d.Results.Review(ctx, c.token, c.key(name, args), in); err != nil {
			return "", err
		}
		s, err := m.d.Views.Read(ctx, c.token, in.TaskID, taskview.TimelineFilter{Limit: 1})
		if err != nil {
			return "", err
		}
		return pretty(map[string]any{
			"task_id": in.TaskID, "result_id": in.CommitID, "outcome": in.Outcome,
			"status": s.Position.Status, "step": s.Position.State, "waiting": s.Position.Waiting, "next_actor": s.NextActor,
		}), nil
	case "read_result":
		if err := required(args, "task_id", "result_id"); err != nil {
			return "", err
		}
		taskID := args.str("task_id")
		page, err := m.d.Views.ReadResult(ctx, c.token, taskID, args.str("result_id"), args.str("cursor"))
		if err != nil {
			return "", err
		}
		out := map[string]any{"task_id": page.TaskID, "result_id": page.ResultID, "text": page.Text}
		if page.NextCursor != "" {
			out["next_cursor"] = page.NextCursor
		}
		if len(page.Files) > 0 {
			listed, err := m.d.Files.List(ctx, c.token, taskID)
			if err != nil {
				return "", err
			}
			addAttachments(out, commit.Commit{Files: page.Files}, fileIndex(listed))
		}
		if len(page.Links) > 0 {
			out["links"] = page.Links
		}
		return pretty(out), nil
	case "read_task":
		if err := required(args, "task_id"); err != nil {
			return "", err
		}
		filter := taskview.TimelineFilter{Limit: timelineLimit}
		if args.str("before") != "" && args.str("after") != "" || args.str("after_task") != "" && (args.str("before") != "" || args.str("after") != "") {
			return "", invalid("before、after、after_task 互斥")
		}
		for _, name := range []string{"before", "after", "after_task"} {
			if raw := args.str(name); raw != "" {
				n, err := strconv.ParseInt(raw, 10, 64)
				if err != nil || n < 0 || (name == "before" && n == 0) {
					return "", invalid("参数 " + name + " 须为有效的时间线序号")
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
		return m.readTask(ctx, c, args.str("task_id"), filter)
	case "wait":
		if err := required(args, "task_id"); err != nil {
			return "", err
		}
		version, ok := args["wait_version"].(float64)
		v := int64(version)
		if !ok || v < 0 || float64(v) != version {
			return "", invalid("请用 read_task 获取 wait_version")
		}
		clear, _ := args["clear"].(bool)
		in := taskcommand.WaitEdit{ResultID: args.str("result_id"), TaskID: args.str("task_id"), Reason: args.str("reason"), Clear: clear, ExpectedVersion: &v}
		tasks, _ := args["tasks"].([]any)
		if !clear && len(tasks) == 0 {
			return "", invalid("等待必须指定依赖任务 tasks，需要答复请用 ask")
		}
		for _, item := range tasks {
			id, ok := item.(string)
			if !ok || id == "" {
				return "", invalid("tasks 需要任务 ID 列表")
			}
			in.Tasks = append(in.Tasks, id)
		}
		if err := m.d.Comments.Wait(ctx, c.token, c.key(name, args), in); err != nil {
			return "", err
		}
		if clear {
			return "已解除等待", nil
		}
		return "已设置等待，请结束本轮。", nil
	case "post_message":
		if err := required(args, "task_id"); err != nil {
			return "", err
		}
		fileIDs, links, err := attachments(args)
		if err != nil {
			return "", err
		}
		ref, err := m.d.Comments.Comment(ctx, c.token, c.key(name, args), taskcommand.Comment{TaskID: args.str("task_id"), Body: args.str("text"), Files: fileIDs, Links: links})
		if err != nil {
			return "", err
		}
		return "已留言（" + ref.CommitID + "）。", nil
	case "answer_question":
		if err := required(args, "task_id", "question_id", "text"); err != nil {
			return "", err
		}
		if _, err := m.d.Questions.Answer(ctx, c.token, c.key(name, args), question.Answer{TaskID: args.str("task_id"), QuestionID: args.str("question_id"), Body: args.str("text")}); err != nil {
			return "", err
		}
		return "已回答。", nil
	case "close_question":
		if err := required(args, "task_id", "question_id", "reason"); err != nil {
			return "", err
		}
		if _, err := m.d.Questions.Close(ctx, c.token, c.key(name, args), question.Close{TaskID: args.str("task_id"), QuestionID: args.str("question_id"), Reason: args.str("reason")}); err != nil {
			return "", err
		}
		return "已关闭问题。", nil
	case "create_task":
		if err := required(args, "title", "goal"); err != nil {
			return "", err
		}
		mode := flow.Acceptance(strings.TrimSpace(args.str("acceptance")))
		if mode != "" && mode != flow.AcceptanceManual && mode != flow.AcceptanceNone {
			return "", invalid("acceptance 只能是 manual 或 none")
		}
		assignee := strings.TrimSpace(args.str("assignee"))
		tagIDs, err := m.tagIDs(ctx, c, args)
		if err != nil {
			return "", err
		}
		ref, err := m.d.Comments.Create(ctx, c.token, c.key(name, args), taskcommand.Create{Title: args.str("title"), Goal: args.str("goal"), Criteria: args.str("criteria"), ProjectID: strings.TrimSpace(args.str("project_id")), ParentID: strings.TrimSpace(args.str("parent_task_id")), Owner: args.str("owner"), Acceptance: mode, Assignee: assignee, Tags: tagIDs})
		if err != nil {
			return "", err
		}
		msg := "已创建任务；"
		if args.str("parent_task_id") != "" {
			msg = "已创建子任务，完成或取消后父任务才能提交结果；"
		}
		if assignee == "" {
			msg += "可用 read_task 查看能否首次分配，或由负责人安排处理人。"
		} else {
			msg += "已分配给 " + assignee + "；Agent（包括你自己）须用 start_work 认领后开始。"
		}
		return pretty(map[string]any{"message": msg, "task_id": ref.TaskID}), nil
	case "list_tags":
		tags, err := m.d.Tags.Tags(ctx, c.token)
		if err != nil {
			return "", err
		}
		out := []map[string]string{}
		ordinary := 0
		for _, t := range tags {
			if !t.Archived {
				out = append(out, map[string]string{"name": t.Name, "description": t.Description})
				if !t.BuiltIn {
					ordinary++
				}
			}
		}
		if ordinary == 0 {
			return pretty(out) + "\n空间还没有其他标签：可以用 ask 请管理员在空间设置中导入推荐标签。", nil
		}
		return pretty(out), nil
	case "assign_task", "reassign":
		if err := required(args, "task_id", "to"); err != nil {
			return "", err
		}
		to := args.str("to")
		if name == "assign_task" {
			in := taskcommand.InitialAssignment{TaskID: args.str("task_id"), Subject: to}
			if err := m.d.Comments.AssignInitial(ctx, c.token, c.key(name, args), in); err != nil {
				return "", err
			}
			return pretty(map[string]string{"task_id": in.TaskID, "assignee": to, "message": "已分配，Agent 须 start_work 认领。"}), nil
		}
		if _, err := m.d.Executions.Assign(ctx, c.token, c.key(name, args), execution.Assignment{RequireAssigned: true, TaskID: args.str("task_id"), Subject: to}); err != nil {
			return "", err
		}
		return pretty(map[string]any{"message": "已改派给 " + to + "；你在该任务上的执行（如有）已失效，停止在该任务上的工作。"}), nil
	case "upload_file":
		return m.uploadFile(ctx, c, args)
	case "read_file":
		if err := required(args, "task_id", "file_id"); err != nil {
			return "", err
		}
		return m.readFile(ctx, c, args.str("task_id"), args.str("file_id"))
	case "find_skills", "read_skill_file":
		if m.d.Skills == nil {
			return "", invalid("未知工具 " + name)
		}
		if name == "find_skills" {
			return m.findSkills(ctx, c, args)
		}
		if err := required(args, "name"); err != nil {
			return "", err
		}
		return m.readSkillFile(ctx, c, args.str("name"), args.str("path"))
	case "cancel_task", "start_work", "ask", "submit_result":
	default:
		return "", invalid("未知工具 " + name)
	}
	if err := required(args, "task_id", "basis"); err != nil {
		return "", err
	}
	b, err := parseBasis(args.str("task_id"), args.str("basis"))
	if err != nil {
		return "", err
	}
	key := c.key(name, args)
	switch name {
	case "cancel_task":
		ref, err := m.d.Controls.Cancel(ctx, c.token, key, flow.Cancel{TaskID: b.TaskID, Reason: args.str("reason")})
		if err != nil {
			return "", err
		}
		return pretty(map[string]any{"task_id": ref.TaskID, "commit_id": ref.CommitID, "status": flow.PhaseCancelled}), nil
	case "start_work":
		s, err := m.d.Executions.Open(ctx, c.token, key, execution.Open{TaskID: b.TaskID})
		if err != nil {
			return "", err
		}
		n := b.next(s)
		return pretty(map[string]any{"message": "已认领执行。长时间工作请定期 post_message 汇报进度。", "basis": n.token()}), nil
	case "ask":
		if err = required(args, "question"); err != nil {
			return "", err
		}
		var opts []string
		raw, _ := args["options"].([]any)
		for _, v := range raw {
			o, ok := v.(string)
			if !ok {
				return "", invalid("options 须为字符串数组")
			}
			opts = append(opts, o)
		}
		s, err := m.d.Questions.Ask(ctx, c.token, key, question.Ask{TaskID: b.TaskID, Body: args.str("question"), Addressee: args.str("to"), Options: opts, Recommended: args.str("recommended")})
		if err != nil {
			return "", err
		}
		to := args.str("to")
		if to == "" {
			to = "负责人"
		}
		return pretty(map[string]any{"message": "已向" + to + "提问；回答前任务不能完成。可继续执行，稍后用 read_task 查看回答。", "basis": b.next(s).token()}), nil
	default: // submit_result
		fileIDs, links, err := attachments(args)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(args.str("result")) == "" && len(fileIDs) == 0 && len(links) == 0 {
			return "", invalid("缺少参数 result（或 files、links）")
		}
		if b.ExecutionID == "" {
			return "", invalid("还没有执行：先 start_work 认领，再用它返回的 basis 提交")
		}
		r, err := m.d.Results.Submit(ctx, c.token, key, delivery.Submit{TaskID: b.TaskID, ExecutionID: b.ExecutionID, Body: args.str("result"), Files: fileIDs, Links: links})
		if err != nil {
			return "", err
		}
		s, err := m.d.Views.Read(ctx, c.token, b.TaskID, taskview.TimelineFilter{})
		if err != nil {
			return "", err
		}
		message := "结果已提交。"
		switch {
		case s.Position.Status == flow.PhaseCompleted:
			message = "结果已提交，任务已完成。"
		case len(s.Questions) > 0 || s.Position.WaitingOnSubtasks:
			message = "结果已提交；任务仍有待处理事项。"
		case s.Position.State == flow.StepAccepting:
			message = "结果已提交，等待负责人验收。"
		}
		out := map[string]any{"message": message, "status": s.Position.Status, "step": s.Position.State, "waiting": s.Position.Waiting, "waiting_on_subtasks": s.Position.WaitingOnSubtasks, "next_actor": s.NextActor, "basis": b.next(r).token()}
		// Receipts written before results were named replay without one.
		if r.ResultID != "" {
			out["result_id"] = r.ResultID
		}
		return pretty(out), nil
	}
}

const timelineLimit = 20

// inboxPage bounds one inbox call; most Agents see a single page.
const inboxPage = 50

// findPage bounds one find_tasks call.
const findPage = 50

// others lists the task's participants besides the caller: who is already
// involved. Anyone in list_people may still be asked.
func others(w taskview.View) []string {
	out := []string{}
	for _, s := range w.Participants {
		if s != w.Viewer {
			out = append(out, s)
		}
	}
	return out
}

func (m *Module) readTask(ctx context.Context, c call, taskID string, filter taskview.TimelineFilter) (string, error) {
	w, err := m.d.Views.Read(ctx, c.token, taskID, filter)
	if err != nil {
		return "", err
	}
	d := w
	// The view carries the newest page, more than the recent entries shown.
	commits := w.Commits
	listed, err := m.d.Files.List(ctx, c.token, taskID)
	if err != nil {
		return "", err
	}
	fileByID := fileIndex(listed)
	byID := map[string]commit.Commit{}
	for _, cm := range commits {
		byID[cm.ID] = cm
	}
	b := basis{TaskID: d.Task.ID}
	if w.Execution != nil {
		b.ExecutionID = w.Execution.ID
	}
	blocked := map[string]string{}
	for action, r := range w.Blocked {
		blocked[action] = r.Code + "：" + r.Message
	}
	questions := []map[string]any{}
	active := w.Position.Status == flow.PhaseActive
	can := map[string]bool{
		"cancel_task":     active && w.CanManage,
		"split":           w.CanSplit,
		"start_work":      w.CanOpen,
		"submit_result":   w.CanSubmit,
		"review_result":   w.CanReview,
		"assign_task":     w.InitialAssignment != "",
		"reassign":        active && w.Assignee != "" && w.CanAssign,
		"post_message":    w.CanComment && !w.ProgressFenced,
		"upload_file":     w.CanUpload,
		"ask":             active && w.CanComment && !w.ProgressFenced,
		"answer_question": false,
		"close_question":  false,
	}
	for _, q := range w.Questions {
		can["answer_question"] = can["answer_question"] || (active && w.CanComment && q.Addressee == w.Viewer)
		can["close_question"] = can["close_question"] || (active && w.CanComment && (q.Asker == w.Viewer || w.Task.Owner == w.Viewer))
		item := map[string]any{"id": q.ID, "question": q.Body, "asked_by": q.Asker, "asked_of": q.Addressee, "for_you": q.Addressee == w.Viewer, "asked_at": q.AskedAt.Format(time.RFC3339)}
		if len(q.Options) > 0 {
			item["options"] = q.Options
		}
		if q.Recommended != "" {
			item["recommended"] = q.Recommended
		}
		questions = append(questions, item)
	}
	timeline := []map[string]any{}
	for _, cm := range commits {
		entry := map[string]any{"id": cm.ID, "task_sequence": strconv.FormatInt(cm.TaskSequence, 10), "sequence": strconv.FormatInt(cm.Sequence, 10), "kind": cm.Kind, "author": cm.Author, "at": cm.CreatedAt.Format(time.RFC3339)}
		if cm.Kind == delivery.KindResult {
			entry["result_id"] = cm.ID
		} else {
			entry["text"] = cm.Body
		}
		if q, ok := byID[cm.RefID]; ok && (cm.Kind == "answer" || cm.Kind == question.KindClosed) {
			entry["answers"] = q.Body
		}
		addAttachments(entry, cm, fileByID)
		timeline = append(timeline, entry)
	}
	tagNames := m.tagNames(ctx, c, d.Task.Tags)
	out := map[string]any{
		"you":        w.Viewer,
		"task_id":    d.Task.ID,
		"title":      d.Task.Title,
		"goal":       d.Task.Goal,
		"criteria":   d.Task.Criteria,
		"acceptance": w.Position.Acceptance,
		"project_id": d.Task.ProjectID,
		"wait":       d.Wait, "wait_version": d.WaitVersion, "can_wait": d.CanWait, "can_clear_wait": d.CanClearWait,
		"owner":               d.Task.Owner,
		"tags":                tagNames,
		"status":              w.Position.Status,
		"step":                w.Position.State,
		"waiting":             w.Position.Waiting,
		"waiting_on_subtasks": w.Position.WaitingOnSubtasks,
		"next_actor":          w.NextActor,
		"assignee":            w.Assignee,
		"can":                 can,
		"assignment_scope":    w.InitialAssignment,
		"blocked":             blocked,
		"open_questions":      questions,
		"participants":        others(w),
		"timeline":            timeline,
		"basis":               b.token(),
	}
	if w.Earlier && len(commits) > 0 {
		out["earlier_before"] = strconv.FormatInt(commits[0].Sequence, 10)
	}
	if w.More && len(commits) > 0 {
		out["next_after_task"] = strconv.FormatInt(commits[len(commits)-1].TaskSequence, 10)
		out["next_after"] = strconv.FormatInt(commits[len(commits)-1].Sequence, 10)
	}
	if e := w.Execution; e != nil {
		x := map[string]any{"writable": e.Writable, "execution_id": e.ID, "agent": e.Subject}
		if !e.ProgressAt.IsZero() {
			x["last_progress_at"] = e.ProgressAt.Format(time.RFC3339)
		}
		out["execution"] = x
	}
	if w.Parent != nil {
		out["parent"] = map[string]any{"task_id": w.Parent.TaskID, "title": w.Parent.Title, "status": w.Parent.Status}
	}
	if len(w.Children) > 0 || w.HiddenChildren {
		subtasks := []map[string]any{}
		for _, c := range w.Children {
			subtasks = append(subtasks, map[string]any{"task_id": c.TaskID, "title": c.Title, "status": c.Status, "step": c.State})
		}
		out["subtasks"] = subtasks
		if w.HiddenChildren {
			out["hidden_subtasks"] = true
		}
	}
	if w.ResultCommit != nil {
		body := []rune(w.ResultCommit.Body)
		r := map[string]any{"result_id": w.ResultCommit.ID, "text": string(body[:min(resultPreview, len(body))]), "truncated": len(body) > resultPreview}
		if len(body) > resultPreview {
			r["read_more"] = "read_result"
		}
		addAttachments(r, *w.ResultCommit, fileByID)
		if w.Review != nil {
			r["review"] = w.Review.Outcome
			if w.Review.Reason != "" {
				r["review_reason"] = w.Review.Reason
			}
		}
		out["current_result"] = r
	}
	return pretty(out), nil
}

// attachments reads the files and links arguments; the commands validate
// them again.
func attachments(args arguments) ([]string, []commit.Link, error) {
	var ids []string
	files, _ := args["files"].([]any)
	for _, v := range files {
		id, ok := v.(string)
		if !ok {
			return nil, nil, invalid("files 须为 file_id 字符串数组")
		}
		ids = append(ids, strings.TrimSpace(id))
	}
	var links []commit.Link
	raw, _ := args["links"].([]any)
	for _, v := range raw {
		o, ok := v.(map[string]any)
		url, _ := o["url"].(string)
		title, _ := o["title"].(string)
		if !ok || url == "" {
			return nil, nil, invalid("links 须为 {url, title} 对象数组")
		}
		links = append(links, commit.Link{URL: strings.TrimSpace(url), Title: strings.TrimSpace(title)})
	}
	if err := attachment.Valid(ids, links); err != nil {
		return nil, nil, err
	}
	return ids, links, nil
}

// resultPreview bounds the current result text in read_task; read_result reads it all.
const resultPreview = 512

func fileIndex(listed []capfile.File) map[string]capfile.File {
	byID := map[string]capfile.File{}
	for _, f := range listed {
		byID[f.ID] = f
	}
	return byID
}

func addAttachments(entry map[string]any, c commit.Commit, byID map[string]capfile.File) {
	if len(c.Files) > 0 {
		list := []map[string]any{}
		for _, id := range c.Files {
			f := byID[id]
			list = append(list, map[string]any{"file_id": id, "name": f.Name, "media_type": f.MediaType, "size": f.Size})
		}
		entry["files"] = list
	}
	if len(c.Links) > 0 {
		entry["links"] = c.Links
	}
}

// mcpReadMax bounds file content returned inline; larger files are downloaded over HTTP.
const mcpReadMax = 512 << 10

func (m *Module) uploadFile(ctx context.Context, c call, args arguments) (string, error) {
	if err := required(args, "task_id", "name"); err != nil {
		return "", err
	}
	text, encoded := args.str("text"), args.str("content_base64")
	if (text == "") == (encoded == "") {
		return "", invalid("text 与 content_base64 须且只能给一个")
	}
	content := []byte(text)
	mediaType := args.str("media_type")
	if encoded != "" {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return "", invalid("content_base64 不是有效的 base64")
		}
		content = raw
	}
	if mediaType == "" {
		mediaType = mime.TypeByExtension(path.Ext(args.str("name")))
		if mediaType == "" && encoded == "" {
			mediaType = "text/plain; charset=utf-8"
		}
	}
	f, err := m.d.Files.Upload(ctx, c.token, c.key("upload_file", args), capfile.Upload{TaskID: args.str("task_id"), Name: args.str("name"), MediaType: mediaType}, bytes.NewReader(content))
	if err != nil {
		return "", err
	}
	return pretty(map[string]any{"message": "已上传；在 submit_result 或 post_message 的 files 中引用它才会出现在任务中。", "file_id": f.ID, "name": f.Name, "size": f.Size}), nil
}

func (m *Module) readFile(ctx context.Context, c call, taskID, fileID string) (string, error) {
	f, body, err := m.d.Files.Open(ctx, c.token, taskID, fileID)
	if err != nil {
		return "", err
	}
	defer body.Close()
	meta := map[string]any{"file_id": f.ID, "name": f.Name, "media_type": f.MediaType, "size": f.Size, "sha256": f.Digest}
	if f.Size > mcpReadMax {
		meta["message"] = "文件过大，未返回内容；用同一凭证 HTTP GET 下载"
		meta["download"] = "/v1/tasks/" + taskID + "/files/" + fileID
		return pretty(meta), nil
	}
	raw, err := io.ReadAll(io.LimitReader(body, mcpReadMax+1))
	if err != nil {
		return "", fault.ErrUnavailable
	}
	if utf8.Valid(raw) {
		meta["text"] = string(raw)
	} else {
		meta["content_base64"] = base64.StdEncoding.EncodeToString(raw)
	}
	return pretty(meta), nil
}

// tagIDs resolves the tag names an Agent gave, ignoring case, to IDs. Whether
// a tag may be attached (archived, too many) stays the create command's rule.
func (m *Module) tagIDs(ctx context.Context, c call, args arguments) ([]string, error) {
	raw, _ := args["tags"].([]any)
	if len(raw) == 0 {
		return nil, nil
	}
	vocabulary, err := m.d.Tags.Tags(ctx, c.token)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, v := range raw {
		name, ok := v.(string)
		if !ok {
			return nil, invalid("tags 须为标签名称字符串数组")
		}
		found := ""
		for _, t := range vocabulary {
			// The built-in tag wins over an older stored tag of the same name.
			if strings.EqualFold(t.Name, strings.TrimSpace(name)) && (found == "" || t.BuiltIn) {
				found = t.ID
			}
		}
		if found == "" {
			return nil, invalid("没有名为「" + name + "」的标签：用 list_tags 查看可用标签")
		}
		ids = append(ids, found)
	}
	return ids, nil
}

// tagNames names a task's tags for read_task; a tag the reader cannot
// resolve is left out rather than shown as an ID.
func (m *Module) tagNames(ctx context.Context, c call, ids []string) []string {
	out := []string{}
	if len(ids) == 0 {
		return out
	}
	vocabulary, err := m.d.Tags.Tags(ctx, c.token)
	if err != nil {
		return out
	}
	for _, id := range ids {
		for _, t := range vocabulary {
			if t.ID == id {
				out = append(out, t.Name)
			}
		}
	}
	return out
}
