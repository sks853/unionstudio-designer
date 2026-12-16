// Package ui 内嵌 Designer 页面自己的片段、样式、脚本与界面词典。
//
// 片段只写 <main> 里的内容：外壳、导航与主题由平台提供，Designer 不复制
// 一份壳子。这样换皮肤、换语言、改侧栏都不会让这里跟着漂移。
package ui

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

// FS 是页面资源。
//
//go:embed page.html designer.css designer.js i18n/*.json
var FS embed.FS

// Dicts 读出界面词典：语言 → 中文源文 → 译文。
//
// 键就是页面里的中文原文，页面与脚本照旧写中文，平台按当前语言换词；
// 缺译的语言少几行也不会让页面空掉，最多是那一条留中文。
func Dicts() (map[string]map[string]string, error) {
	entries, err := fs.ReadDir(FS, "i18n")
	if err != nil {
		return nil, fmt.Errorf("读取界面词典目录: %w", err)
	}
	out := make(map[string]map[string]string, len(entries))
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		lang := strings.TrimSuffix(name, ".json")
		raw, err := FS.ReadFile(path.Join("i18n", name))
		if err != nil {
			return nil, fmt.Errorf("读取 %s: %w", name, err)
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("解析 %s: %w", name, err)
		}
		out[lang] = m
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("界面词典为空")
	}
	return out, nil
}