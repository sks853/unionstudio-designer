package designer

// 目录浏览：给设计器页面里的平台选择器（USPicker）提供数据源。
//
// 选择器本身是平台组件，它按 /api/fs 的形状取数；设计器有自己的进程与路由表，
// 所以在这里按同样的查询参数与同样的返回结构再挂一份，前端只需要把地址换成
// /api/designer/fs。列的仍然是本机磁盘，不锁根目录——选工程也要能跨盘。

import (
	"net/http"
	"strconv"
	"strings"

	"unionstudio/platform/fspick"
)

// handleFS 列目录：GET /api/designer/fs?path=&mode=file|dir|both&ext=zip&limit=
func (m *Module) handleFS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := fspick.DefaultLimit
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 20000 {
			limit = n
		}
	}
	out, err := fspick.List(q.Get("path"), fspick.Options{
		Mode:     q.Get("mode"),
		Ext:      splitExt(q.Get("ext")),
		Limit:    limit,
		ShowHide: q.Get("hidden") == "1",
		// 设计器的家是自己的运行根：工程都在 <根>/projects 下，
		// 选择器第一次打开时不该落进当前用户的主目录。
		Home: m.opts.Root,
	})
	if err != nil {
		fail(w, http.StatusBadRequest, "fs_list_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// splitExt 把 "zip,7z" 拆成不带点的小写扩展名。
func splitExt(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		p := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(part), "."))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
