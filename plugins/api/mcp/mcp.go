// Package mcp adapts the shared task commands to the Model Context Protocol
// (Streamable HTTP, JSON responses only) so an Agent connects with one URL and
// its business credential. It is a protocol adapter like api/work: every
// rule, authorization, version and idempotency check stays in the commands it
// calls. It keeps no per-session state and starts no background work.
package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/lengzhao/pluginkit"
	"github.com/lengzhao/taskloom/cap/acceptance"
	"github.com/lengzhao/taskloom/cap/authorization"
	"github.com/lengzhao/taskloom/cap/catalog"
	"github.com/lengzhao/taskloom/cap/delivery"
	capdirectory "github.com/lengzhao/taskloom/cap/directory"
	"github.com/lengzhao/taskloom/cap/execution"
	"github.com/lengzhao/taskloom/cap/fault"
	capfile "github.com/lengzhao/taskloom/cap/file"
	"github.com/lengzhao/taskloom/cap/flow"
	"github.com/lengzhao/taskloom/cap/httpapi"
	"github.com/lengzhao/taskloom/cap/question"
	"github.com/lengzhao/taskloom/cap/taskcommand"
	"github.com/lengzhao/taskloom/cap/taskview"
	"github.com/lengzhao/taskloom/runtime/httpx"
)

// Local interfaces limit the adapter to supported operations. Result review
// requires the current reviewer, enforced by the shared command.
type commenter interface {
	Wait(context.Context, string, string, taskcommand.WaitEdit) error
	AssignInitial(ctx context.Context, token, key string, in taskcommand.InitialAssignment) error
	Comment(ctx context.Context, credential, key string, in taskcommand.Comment) (taskcommand.Ref, error)
	Create(ctx context.Context, credential, key string, in taskcommand.Create) (taskcommand.Ref, error)
}
type claimer interface {
	Open(ctx context.Context, token, key string, in execution.Open) (flow.Ref, error)
	// Assign hands the task to another handler (reassign).
	Assign(ctx context.Context, token, key string, in execution.Assignment) (flow.Ref, error)
}
type results interface {
	delivery.Commands
	acceptance.Commands
}
type directory interface {
	People(ctx context.Context, credential string, q authorization.MemberQuery) (capdirectory.PeoplePage, error)
}
type asker interface {
	Ask(ctx context.Context, token, key string, in question.Ask) (flow.Ref, error)
	Answer(ctx context.Context, token, key string, in question.Answer) (flow.Ref, error)
	Close(ctx context.Context, token, key string, in question.Close) (flow.Ref, error)
}

// tagReader is the tag vocabulary an Agent picks subtask tags from.
type tagReader interface {
	Tags(ctx context.Context, credential string) ([]catalog.Tag, error)
}

type projectCatalog interface {
	SaveProject(context.Context, string, string, catalog.ProjectEdit) (string, error)
	Projects(context.Context, string) ([]catalog.Project, error)
}

type files interface {
	capfile.Commands
	capfile.Queries
}

// Deps has eleven fields, one per Agent-facing capability. Like api/work it
// only translates a protocol; splitting it would scatter one tool table across
// adapters without separating any rule. Project discovery and creation share a catalog,
// separate from tag lookup even when both use the same catalog. Skills is optional: the skill module
// group is an overlay, and without it the skill tools are not offered.
type Deps struct {
	Controls   flow.Commands    `json:"controls"`
	Comments   commenter        `json:"comments"`
	Views      taskview.Queries `json:"views"`
	Executions claimer          `json:"executions"`
	Results    results          `json:"results"`
	Questions  asker            `json:"questions"`
	// People is the member directory an Agent searches for whom to ask.
	People directory `json:"people"`
	// Files uploads and reads task files an Agent attaches or receives.
	Files files `json:"files"`
	// Tags is the vocabulary read to name tags and resolve them to IDs.
	Tags     tagReader      `json:"tags"`
	Projects projectCatalog `json:"projects"`
	// Skills finds approved skills, reads their files and signs download links.
	Skills skillShelf `json:"skills,omitempty"`
}
type Module struct{ d Deps }

func init() {
	pluginkit.Register("api/mcp", func(_ struct{}, d Deps) (*Module, error) {
		if d.Controls == nil || d.Comments == nil || d.Views == nil || d.Executions == nil || d.Results == nil || d.Questions == nil || d.People == nil || d.Files == nil || d.Tags == nil || d.Projects == nil {
			return nil, fault.ErrInput
		}
		return &Module{d}, nil
	})
}

func (m *Module) Routes() []httpapi.Route {
	return []httpapi.Route{{Method: "POST", Path: "/mcp", Operation: "mcp.call", Handler: http.HandlerFunc(m.serve)}}
}

const serverVersion = "0.4.0"

var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

const instructions = `Taskloom 任务协作。你可以是处理人或负责人。推荐流程：
1. inbox 查看等你处理的任务；巡查项目用 list_projects 找项目 ID，再用 find_tasks 按项目、状态、处理人等筛选；read_task 读取期望结果、验收标准、下一步等谁、不能操作的原因和最近时间线。
2. start_work 认领执行。执行不会超时，但负责人看“最近进展时间”判断你是否卡住：长时间工作请每 10～15 分钟用 post_message 汇报一次进度。
3. inbox 里也可能是别人向你提的问题（next_actor 为 addressee）：read_task 查看 open_questions 中 for_you 为 true 的，用 answer_question 回答。
   未分配时先看 can.assign_task 和 assignment_scope，再用 assign_task 分配。任务不适合你或需要别人接手时，用 reassign 改派（你是当前处理人或这次分配是你做的）。
   用 post_message 汇报进度或回复人的引导；遇到需要人决定或需要别人协助的问题，用 ask 提问（默认问负责人），需要别人协助时先用 list_people 找到对方，再用 to 指定（未回答前任务不能完成）。
4. 推进目标时保留自己的目标任务，按需用 create_task 创建并分派子任务。核对实际交付和验收标准，缺少证据时补做，子任务结束不保证目标达标。
5. 有可推进的工作先继续。需要答复用 ask，不要为同一问题再设等待。需要他人完成工作时创建并分配任务。直接子任务已有自动阻塞，仅依赖其他任务时用 wait 指定任务 ID 并结束本轮。完成后用 submit_result 明确提交结果（普通留言不算交付）。被退回时按原因修改后再提交。
   交付文件时先 upload_file 得到 file_id，再在 submit_result 或 post_message 的 files 中引用；链接放 links。时间线和结果里的文件用 read_file 读取。
验收需等独立报告时，在实施卡用 wait 指定当前 result_id 和报告任务 ID，成功后结束本轮。依赖结束后核对报告，不能自动通过。仅在已明确决定取消时，对可管理的活跃任务用 cancel_task 并说明原因，取消不可逆。
作为当前验收人（负责人或本次受托的 Agent），当 next_actor 为 reviewer 且 can.review_result 为 true 时，核对验收标准和交付后用 review_result 验收指定的 current_result.result_id。
被退回时执行仍然有效；任务被转交或取消后，你的执行会立即失效（写入被拒绝），此时停止在该任务上的工作。
创建顶层任务前用 list_projects 匹配可归入的项目，无合适项目时用 create_project 新建，再传 project_id。修改已有任务时按工具要求使用 read_task 返回的 basis；失败时错误以 [code] 开头，遇到冲突先重新 read_task 再决定。`

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (m *Module) serve(w http.ResponseWriter, r *http.Request) {
	token := httpx.Credential(r)
	parseStatus := http.StatusOK
	if strings.Trim(r.Header.Get("MCP-Protocol-Version"), " \t") >= modernVersion {
		parseStatus = http.StatusBadRequest
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeProtocolError(w, nil, parseStatus, &rpcError{Code: -32700, Message: "parse error"})
		return
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '[' {
		writeProtocolError(w, nil, parseStatus, &rpcError{Code: -32600, Message: "batch requests are not supported"})
		return
	}
	var msg rpcMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		writeProtocolError(w, nil, parseStatus, &rpcError{Code: -32700, Message: "parse error"})
		return
	}
	modern, problem := protocol(r, msg)
	if problem != nil {
		writeProtocolError(w, msg.ID, http.StatusBadRequest, problem)
		return
	}
	if modern {
		if msg.JSONRPC != "2.0" || msg.Method == "" || (len(msg.ID) > 0 && !validRequestID(msg.ID)) {
			writeProtocolError(w, msg.ID, http.StatusBadRequest, &rpcError{Code: -32600, Message: "invalid JSON-RPC request"})
			return
		}
		m.serveModern(w, r, msg, token)
		return
	}
	if len(msg.ID) == 0 || msg.Method == "" { // notification or client response
		w.WriteHeader(http.StatusAccepted)
		return
	}
	session := r.Header.Get("Mcp-Session-Id")
	if msg.Method == "initialize" {
		session = newSession()
		w.Header().Set("Mcp-Session-Id", session)
	}
	writeRPC(w, m.handle(r.Context(), call{token: token, session: session, request: msg.ID, baseURL: baseURL(r)}, msg))
}

// instructions and tools add the skill part only when skills are wired.
func (m *Module) instructions() string {
	if m.d.Skills == nil {
		return instructions
	}
	return instructions + skillInstructions
}
func (m *Module) tools() []tool {
	if m.d.Skills == nil {
		return toolList()
	}
	return append(toolList(), skillTools()...)
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func newSession() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Module) handle(ctx context.Context, c call, msg rpcMessage) rpcResponse {
	reply := func(result any) rpcResponse { return rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: result} }
	switch msg.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		version := protocolVersions[0]
		for _, v := range protocolVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		return reply(map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "taskloom", "version": serverVersion},
			"instructions":    m.instructions(),
		})
	case "ping":
		return reply(map[string]any{})
	case "tools/list":
		return reply(map[string]any{"tools": m.tools()})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: msg.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		text, err := m.call(ctx, c, p.Name, p.Arguments)
		if err != nil {
			return reply(map[string]any{"content": []map[string]string{{"type": "text", "text": explain(err)}}, "isError": true})
		}
		return reply(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}})
	default:
		return rpcResponse{JSONRPC: "2.0", ID: msg.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + msg.Method}}
	}
}
