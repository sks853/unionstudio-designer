# 架构

## 形态

Designer 不是一个独立 Web 应用，而是**一个 US 产品**：

```
platform.Run(Options{Pages, Modules})
        │
        ├── 页面 /p/designer        （片段 + go:embed 资源）
        └── 模块 designer.Module    （/api/designer/*）
```

这样做的收益是具体的：宿主已有的控制台外壳、主题、i18n、导航、管理面鉴权、插件池都能直接用；"装进平台看效果"这一步不需要再搭一个宿主，Designer 装的就是它自己所在实例。

代价也要说清楚：页面片段只写 `<main>` 内容，壳子的 `nav.<id>` 与 `page.<id>.sub` 文案来自内核字典，产品加不了键。Designer 在脚本里于壳子渲染后把这两处文字改回自己的说法（`patchShell`），这是当前 US 版本下的最小绕行，不是设计目标。

## 分层

```
internal/designer   HTTP 边界：参数校验、状态装配、错误码
internal/workspace  工作区/单元模型、登记表、路径安全
internal/scaffold   模板生成
internal/codeintel  AST 索引、补全、诊断、交叉校验
internal/probe      协议联调
internal/buildx     构建、打包、安装
internal/ui         页面与静态资源
```

依赖方向自上而下，`codeintel` 与 `probe` 不认识 HTTP，也不认识工作区之外的东西；`designer` 只做编排。这样补全与联调都能在测试里单独跑。

## 数据

```
<实例根>/                         run/
  config.json                     listen / admin_listen / shared_dir=shared
  .designer/state.json            工作区登记表（id、名称、路径、单元数、active）
  workspaces/
    <名称>/                       工作区根
      designer.workspace.json     自我描述：schema、name、units[]
      units/
        <id>/                    单元根，目录名即插件 id
          plugin.json
          main.go / page.html
          go.mod                  replace unionstudio => <相对或绝对 US 根>
          README.md .gitignore
          .designer/              打包产物、临时构建输出
  shared/plugins/                 本实例插件池
```

工作区是普通目录，可以放在任意位置（"打开目录"支持绝对路径）。登记表只记引用，注销不删文件。

## 请求流

**编辑**：`GET /file` 读文本 → 浏览器改 → `PUT /file` 原子写（临时文件 + rename）。
**补全**：`POST /complete {content, offset}` → `codeintel.Complete`。offset 由浏览器给出，是 UTF-16 码元数；接口边界统一换算成字节偏移（`utf16ToByte`），否则中文注释会让补全落到错误位置。
**诊断**：`POST /diagnose` → 语法与语义检查 + `CheckUnit` 的清单交叉检查，合并成一份 issue 列表。
**构建**：`POST /build` → `go build -trimpath -buildvcs=false -o <entry> .`，`Dir=单元目录`、`GOWORK=off`、`GOFLAGS=-mod=mod`、180s 超时。
**联调**：`POST /probe` → 注入环境 → 起进程 → 读握手 → 发请求 → 自动应答宿主方法 → 收响应 → 结束进程 → 返回帧时间线。
**安装**：`POST /install` → 构建 → 打包（只收运行期文件）→ `POST /api/plugins/install` → 常驻再启动服务 → 回查。

## 扩展点

- **新单元类型**：`designer.unitTypes()` 加一项，`scaffold` 加模板分支，`workspace.Unit` 的 `type` 天然可存。其余层不需要改。
- **新补全来源**：`codeintel.Build` 的包列表目前是写死的两处（`plugin`、`sdk`），因为它们是插件的公开契约；要扩到别的包，改这里即可，索引结构不区分来源。
- **新宿主方法**：`probe.answerHost` 的 switch 是唯一处，平台加了方法就在这里补应答。

## 已知边界

- 高亮是词法级，不做语义着色；补全依赖文本模式识别接收者类型，变量名不在命名约定内时需要显式声明类型。
- 联调只走 stdio 一帧一问一答，不模拟 service 的长时间并发连接；心跳只用于确认常驻进程活着。
- 页面资源通过模块路由 `/designer/assets/{name}` 提供，不复用内核 `/assets/`（那是平台的样式与脚本）。