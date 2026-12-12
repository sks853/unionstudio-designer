// Package ui 内嵌 Designer 页面自己的片段、样式与脚本。
//
// 片段只写 <main> 里的内容：外壳、导航与主题由平台提供，Designer 不复制
// 一份壳子。这样换皮肤、换语言、改侧栏都不会让这里跟着漂移。
package ui

import "embed"

// FS 是页面资源。
//
//go:embed page.html designer.css designer.js
var FS embed.FS
