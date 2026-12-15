package designer

import (
	"strings"

	"unionstudiodesigner/internal/scaffold"
)

// userMainBlock 检查作者是否自己写了 main。插件没有自己的主函数：
// 进程由 US 拉起，入口由构建器注入，作者只写五个时态与 Handle。
// 返回非空即表示要拦下这次构建/发布/安装/运行。
func userMainBlock(dir string) string {
	hits, err := scaffold.CheckUserMain(dir)
	if err != nil || len(hits) == 0 {
		return ""
	}
	return "插件不能自己写 main（" + strings.Join(hits, "、") + "）：入口由构建器注入，初始化写在 Create 里"
}
