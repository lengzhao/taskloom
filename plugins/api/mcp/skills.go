package mcp

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/skills"
)

// skillShelf is what an Agent may do with the skill control plane: find
// usable skills, read their files, and get signed download links. It is
// wired only when the deployment mounts the skill module group; without it
// the skill tools are not listed.
type skillShelf interface {
	Search(ctx context.Context, token string, q skills.Query) (skills.Page, error)
	Resolve(ctx context.Context, token, name string) (skills.ReleaseInfo, error)
	Open(ctx context.Context, token, ref string) (skills.Release, io.ReadCloser, error)
	Grant(ctx context.Context, token, ref string) (skills.Grant, error)
}

const (
	skillPageSize  = 50
	skillFileLimit = 200 // files listed with SKILL.md
)

const skillInstructions = `
Skill：find_skills 列出空间内可用的 skill（名称、版本、描述、sha256 与带签名的下载地址 base_url+url，无需凭据，限时有效）。
有 shell 时：下载 zip，核对 sha256，解压到 ~/.cache/taskloom-skills/<name>/<version>/（已存在则复用），再按其中 SKILL.md 执行，脚本与参考文件按相对路径使用。
没有 shell 时：用 read_skill_file 读 SKILL.md（同时列出包内文件），需要时再按路径读参考文件。`

func skillTools() []tool {
	str := func(desc string) map[string]any { return prop("string", desc) }
	return []tool{
		{"find_skills", "列出空间内可用的 skill（审核通过的；部署关闭审核时发布即视为通过）：name、version、description、sha256、size 和带签名的下载地址 url（拼在返回的 base_url 之后，HTTP GET 即可下载 zip，不需要凭据，在 expires_at 前有效）。query 留空按名字浏览，填写则按关键词检索。返回 next_cursor 时，把它作为 cursor 取下一页。下载后核对 sha256，解压到 ~/.cache/taskloom-skills/<name>/<version>/ 再按 SKILL.md 使用。", schema(nil, map[string]any{"query": str("可选：关键词"), "cursor": str("可选：上一页返回的 next_cursor")})},
		{"read_skill_file", "读取一个可用 skill 包内的文本文件，适合不能下载或执行的环境。path 留空读 SKILL.md，并列出包内全部文件；再按列出的相对路径读参考文件。脚本需要执行时，改用 find_skills 的下载地址。", schema([]string{"name"}, map[string]any{"name": str("skill 名称（find_skills 返回的 name）"), "path": str("可选：包内相对路径，如 references/checklist.md；默认 SKILL.md")})},
	}
}

func (m *Module) findSkills(ctx context.Context, c call, args arguments) (string, error) {
	page := 1
	if cur := args.str("cursor"); cur != "" {
		n, err := strconv.Atoi(cur)
		if err != nil || n < 1 {
			return "", invalid("cursor 无效：原样传入上一页返回的 next_cursor")
		}
		page = n
	}
	q := skills.Query{Q: strings.TrimSpace(args.str("query")), Page: page, Size: skillPageSize, Trust: skills.TrustApproved}
	var p skills.Page
	var err error
	switch {
	case q.Q == "":
		p, err = m.d.Skills.Search(ctx, c.token, q)
	case utf8.RuneCountInString(q.Q) < 2:
		q.Match = skills.MatchName
		p, err = m.d.Skills.Search(ctx, c.token, q)
	default:
		// bm25 ranks best; a deployment may enable only lexical.
		q.Match = skills.MatchBM25
		if p, err = m.d.Skills.Search(ctx, c.token, q); errors.Is(err, fault.ErrInput) {
			q.Match = skills.MatchLexical
			p, err = m.d.Skills.Search(ctx, c.token, q)
		}
	}
	if err != nil {
		return "", err
	}
	items := make([]map[string]any, 0, len(p.Items))
	var expires time.Time
	for _, it := range p.Items {
		g, err := m.d.Skills.Grant(ctx, c.token, it.Release.Ref)
		if errors.Is(err, fault.ErrNotFound) {
			continue // rejected or archived since the search
		}
		if err != nil {
			return "", err
		}
		if expires.IsZero() || g.Expires.Before(expires) {
			expires = g.Expires
		}
		items = append(items, map[string]any{"name": it.Name, "version": it.Release.Version, "description": it.Release.Description,
			"sha256": it.Release.Digest, "size": it.Release.Size, "url": g.Path()})
	}
	out := map[string]any{"base_url": c.baseURL, "skills": items}
	if len(items) == 0 {
		out["message"] = "没有可用的 skill"
	} else {
		out["expires_at"] = expires.UTC().Format(time.RFC3339)
	}
	if page*skillPageSize < p.Total {
		out["next_cursor"] = strconv.Itoa(page + 1)
	}
	return pretty(out), nil
}

func (m *Module) readSkillFile(ctx context.Context, c call, name, file string) (string, error) {
	if file == "" {
		file = "SKILL.md"
	}
	clean := path.Clean(strings.TrimPrefix(file, "./"))
	if clean == "." || strings.HasPrefix(clean, "../") || clean == ".." || path.IsAbs(clean) {
		return "", invalid("path 须为包内相对路径")
	}
	info, err := m.d.Skills.Resolve(ctx, c.token, name)
	if err != nil {
		return "", err
	}
	if info.Trust != skills.TrustApproved {
		return "", invalid("skill " + name + " 当前版本未审核通过或已被拒绝，不能使用；用 find_skills 查看可用的 skill")
	}
	rel, body, err := m.d.Skills.Open(ctx, c.token, info.Ref)
	if err != nil {
		return "", err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, rel.Size+1))
	if err != nil || int64(len(raw)) != rel.Size {
		return "", fault.ErrUnavailable
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", fault.ErrUnavailable // publication checked the archive
	}
	root := rel.Name + "/"
	out := map[string]any{"name": rel.Name, "version": rel.Version, "sha256": rel.Digest, "path": clean}
	var found *zip.File
	var listing []map[string]any
	for _, f := range zr.File {
		rest, ok := strings.CutPrefix(f.Name, root)
		if !ok || rest == "" || strings.HasSuffix(rest, "/") {
			continue
		}
		if rest == clean {
			found = f
		}
		if len(listing) < skillFileLimit {
			listing = append(listing, map[string]any{"path": rest, "size": f.UncompressedSize64})
		}
	}
	if clean == "SKILL.md" {
		out["files"] = listing
		if len(zr.File) > skillFileLimit {
			out["files_truncated"] = true
		}
	}
	if found == nil {
		return "", invalid("包内没有 " + clean + "；path 留空读 SKILL.md 可列出全部文件")
	}
	if found.UncompressedSize64 > mcpReadMax {
		out["message"] = "文件过大，未返回内容；用 find_skills 的下载地址获取整个包"
		return pretty(out), nil
	}
	rc, err := found.Open()
	if err != nil {
		return "", fault.ErrUnavailable
	}
	defer rc.Close()
	text, err := io.ReadAll(io.LimitReader(rc, mcpReadMax+1))
	if err != nil {
		return "", fault.ErrUnavailable
	}
	if !utf8.Valid(text) {
		out["message"] = "不是文本文件，未返回内容；用 find_skills 的下载地址获取整个包"
		return pretty(out), nil
	}
	out["text"] = string(text)
	return pretty(out), nil
}

// baseURL is the API root the caller reached this endpoint through, so a
// signed path resolves for the same client wherever the server is deployed.
func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host + strings.TrimSuffix(r.URL.Path, "/mcp")
}
