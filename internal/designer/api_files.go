package designer

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"unionstudio/platform/plugin"

	"unionstudiodesigner/internal/scaffold"
	"unionstudiodesigner/internal/workspace"
)

// handleFileGet 读一个文本文件。
func (m *Module) handleFileGet(w http.ResponseWriter, r *http.Request) {
	_, _, dir, err := m.target(query(r, "ws"), query(r, "unit"))
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	rel := query(r, "path")
	full, err := workspace.SafeJoin(dir, rel)
	if err != nil {
		fail(w, http.StatusBadRequest, "bad_path", err.Error())
		return
	}
	text, err := workspace.ReadText(full)
	if err != nil {
		fail(w, http.StatusBadRequest, "read_failed", err.Error())
		return
	}
	var mtime string
	if st, err := os.Stat(full); err == nil {
		mtime = strconv.FormatInt(st.ModTime().UnixNano(), 10)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":     filepath.ToSlash(rel),
		"content":  text,
		"editable": workspace.Editable(rel) && !scaffold.EntryOwned(rel),
		"language": languageOf(rel),
		"size":     len(text),
		"mtime":    mtime,
	})
}

// handleFilePut 保存一个文件。
// base_mtime 是打开这份内容时磁盘的修改时间：外部工具改过磁盘时两边对不上，
// 直接覆盖会把别人的改动吞掉，所以回 409 让页面问一句「用哪份」。
func (m *Module) handleFilePut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS        string `json:"ws"`
		Unit      string `json:"unit"`
		Path      string `json:"path"`
		Content   string `json:"content"`
		BaseMtime string `json:"base_mtime"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	_, _, dir, err := m.target(req.WS, req.Unit)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	full, err := workspace.SafeJoin(dir, req.Path)
	if err != nil {
		fail(w, http.StatusBadRequest, "bad_path", err.Error())
		return
	}
	if scaffold.EntryOwned(req.Path) {
		fail(w, http.StatusForbidden, "entry_owned", "main.go 是设计器生成的入口（sdk.Run / sdk.RunService），业务写在 plugin.go")
		return
	}
	if req.BaseMtime != "" {
		if st, err := os.Stat(full); err == nil {
			cur := strconv.FormatInt(st.ModTime().UnixNano(), 10)
			if cur != req.BaseMtime {
				disk, _ := workspace.ReadText(full)
				writeJSON(w, http.StatusConflict, map[string]any{
					"error":   map[string]string{"code": "conflict", "message": "这份文件在磁盘上被别的程序改过了"},
					"content": disk,
					"mtime":   cur,
				})
				return
			}
		}
	}
	if err := workspace.WriteText(full, req.Content); err != nil {
		fail(w, http.StatusBadRequest, "write_failed", err.Error())
		return
	}
	var mtime string
	if st, err := os.Stat(full); err == nil {
		mtime = strconv.FormatInt(st.ModTime().UnixNano(), 10)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "size": len(req.Content), "mtime": mtime})
}

// handleFileOp 处理新建 / 重命名 / 删除 / 建目录。
func (m *Module) handleFileOp(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS   string `json:"ws"`
		Unit string `json:"unit"`
		Op   string `json:"op"`
		Path string `json:"path"`
		To   string `json:"to"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	_, _, dir, err := m.target(req.WS, req.Unit)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	full, err := workspace.SafeJoin(dir, req.Path)
	if err != nil {
		fail(w, http.StatusBadRequest, "bad_path", err.Error())
		return
	}
	switch req.Op {
	case "new":
		if scaffold.EntryOwned(req.Path) {
			fail(w, http.StatusForbidden, "entry_owned", "main.go 是设计器生成的入口，不需要手写")
			return
		}
		if !workspace.Editable(req.Path) {
			fail(w, http.StatusBadRequest, "bad_ext", "只能新建文本文件（.go/.json/.html/.css/.js/.md/.txt 等）")
			return
		}
		if _, err := os.Stat(full); err == nil {
			fail(w, http.StatusConflict, "exists", "文件已存在")
			return
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			fail(w, http.StatusInternalServerError, "mkdir_failed", err.Error())
			return
		}
		if err := os.WriteFile(full, []byte(""), 0o644); err != nil {
			fail(w, http.StatusInternalServerError, "create_failed", err.Error())
			return
		}
	case "mkdir":
		if err := os.MkdirAll(full, 0o755); err != nil {
			fail(w, http.StatusInternalServerError, "mkdir_failed", err.Error())
			return
		}
	case "rename":
		if scaffold.EntryOwned(req.Path) || scaffold.EntryOwned(req.To) {
			fail(w, http.StatusForbidden, "entry_owned", "main.go 是设计器生成的入口，不能改名或改名到它")
			return
		}
		to, err := workspace.SafeJoin(dir, req.To)
		if err != nil {
			fail(w, http.StatusBadRequest, "bad_path", err.Error())
			return
		}
		if _, err := os.Stat(to); err == nil {
			fail(w, http.StatusConflict, "exists", "目标已存在")
			return
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			fail(w, http.StatusInternalServerError, "mkdir_failed", err.Error())
			return
		}
		if err := os.Rename(full, to); err != nil {
			fail(w, http.StatusInternalServerError, "rename_failed", err.Error())
			return
		}
	case "delete":
		rel := filepath.ToSlash(req.Path)
		if scaffold.EntryOwned(rel) {
			fail(w, http.StatusForbidden, "entry_owned", "main.go 是设计器生成的入口，构建前会自动重建，不需要删")
			return
		}
		if rel == "plugin.json" || strings.HasPrefix(rel, ".git") {
			fail(w, http.StatusBadRequest, "protected", "plugin.json 与版本控制文件不通过这里删除")
			return
		}
		if st, err := os.Stat(full); err == nil && st.IsDir() {
			fail(w, http.StatusBadRequest, "is_dir", "这是目录，不能按文件删除")
			return
		}
		if err := os.Remove(full); err != nil {
			fail(w, http.StatusInternalServerError, "delete_failed", err.Error())
			return
		}
	default:
		fail(w, http.StatusBadRequest, "bad_op", "未知操作: "+req.Op)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleManifestGet 返回清单原文、解析结果与一致性检查。
func (m *Module) handleManifestGet(w http.ResponseWriter, r *http.Request) {
	_, _, dir, err := m.target(query(r, "ws"), query(r, "unit"))
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m.idx.CheckUnit(dir))
}

// handleManifestPut 保存清单：先用平台自己的解析器验一遍，再落盘。
func (m *Module) handleManifestPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS       string          `json:"ws"`
		Unit     string          `json:"unit"`
		Manifest json.RawMessage `json:"manifest"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	_, _, dir, err := m.target(req.WS, req.Unit)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	if len(bytes.TrimSpace(req.Manifest)) == 0 {
		fail(w, http.StatusBadRequest, "bad_params", "manifest 不能为空")
		return
	}
	if _, err := plugin.ParseManifest(req.Manifest); err != nil {
		fail(w, http.StatusBadRequest, "invalid_manifest", err.Error())
		return
	}
	// 统一格式：手写清单最容易出现的是缩进与字段顺序不一致。
	var buf bytes.Buffer
	if err := json.Indent(&buf, req.Manifest, "", "  "); err != nil {
		fail(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	buf.WriteByte('\n')
	if err := workspace.WriteFileAtomic(filepath.Join(dir, plugin.ManifestFile), buf.Bytes()); err != nil {
		fail(w, http.StatusInternalServerError, "write_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, m.idx.CheckUnit(dir))
}

// handleComplete 给出一处补全。
func (m *Module) handleComplete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS      string `json:"ws"`
		Unit    string `json:"unit"`
		Path    string `json:"path"`
		Content string `json:"content"`
		Offset  int    `json:"offset"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	res := m.idx.Complete(req.Content, utf16ToByte(req.Content, req.Offset))
	writeJSON(w, http.StatusOK, res)
}

// utf16ToByte 把浏览器里的偏移（UTF-16 码元数）换成 Go 字符串的字节下标。
// 编辑器的 selectionStart 以 UTF-16 计数，而 AST 与切片都按字节——中文注释
// 会让两者差出三倍，直接混用会把补全算到别的位置上。
func utf16ToByte(s string, units int) int {
	if units <= 0 {
		return 0
	}
	off, seen := 0, 0
	for off < len(s) {
		if seen >= units {
			return off
		}
		r, size := utf8.DecodeRuneInString(s[off:])
		if r >= 0x10000 {
			seen += 2
		} else {
			seen++
		}
		off += size
	}
	return len(s)
}

// handleDiagnose 诊断一份代码；清单与代码的交叉检查在同一个响应里返回。
func (m *Module) handleDiagnose(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WS      string `json:"ws"`
		Unit    string `json:"unit"`
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := readJSON(r, &req); err != nil {
		fail(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	_, _, dir, err := m.target(req.WS, req.Unit)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	text := req.Content
	if text == "" && strings.HasSuffix(req.Path, ".go") {
		if full, err := workspace.SafeJoin(dir, req.Path); err == nil {
			text, _ = workspace.ReadText(full)
		}
	}
	var issues []any
	if strings.HasSuffix(req.Path, ".go") {
		st := m.idx.CheckUnit(dir)
		for _, it := range m.idx.Diagnose(text, req.Path, st.Manifest) {
			issues = append(issues, it)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"issues": issues})
}

func languageOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".json":
		return "json"
	case ".html":
		return "html"
	case ".css":
		return "css"
	case ".js":
		return "js"
	case ".md":
		return "md"
	}
	if filepath.Base(path) == "go.mod" {
		return "go"
	}
	return "text"
}
