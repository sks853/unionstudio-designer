# 架构

## 形态

Designer 不是一个独立 Web 应用，而是**一个 US 产品**：

```
platform.Run(Options{Pages, Modules})
        │
        ├── 页面 /p/designer        （片段 + go:embed 资源）
        └── 模块 designer.Module    （/api/designer/*）
```

这样做的收益是具体的：平台已有的控制台外壳、主题、i18n、导航、管理面鉴权、插件池都能直接用；"装进平台看效果"这一步不需要再搭一个壳，Designer 装的就是它自己所在实例。

代价也要说清楚：页面片段只写 `<main>` 内容，导航、副标题、浏览器标题等壳子文案走平台字典（内核先合并产品词典再渲染），产品侧不改壳子 DOM；Designer 只在 `Dict` 里注册 `nav.designer` 一条。

## 分层

```
internal/designer   HTTP 边界：参数校验、状态装配、错误码
internal/workspace  工程文件 .uspp、单元模型、登记表、路径安全
internal/scaffold   模板生成、go.mod 与入口文件接管
internal/codeintel  AST 索引、补全、诊断、交叉校验
internal/probe      协议联调
internal/debugger   stdio 调试会话（断点、单步、快照）
internal/preview    预览进程托管与反代
internal/buildx     构建、打包、安装
internal/ui         页面、静态资源与界面词典
```

依赖方向自上而下，`codeintel`、`probe`、`debugger` 不认识 HTTP，也不认识工程之外的东西；`designer` 只做编排。这样补全、联调、调试都能在测试里单独跑。

界面语言由平台提供：`internal/ui/i18n/<lang>.json` 是「中文源文 → 译文」的词典，编译时内嵌，启动时并进平台字典，页面与脚本照旧写中文，按当前语言换词。六种译文与平台内置的七种语言对齐，缺一条只留中文，不会让页面空掉。翻译只换界面自己的字：`textarea`、`pre`、`code` 里的内容，以及标了 `data-raw` 的节点（插件描述、能力名、文件路径、问题原文）一律原样显示，不替作者改数据。

工程配置页：文件树顶上那一行是工程文件 `<目录名>.uspp`，双击打开的就是这份工程的配置页，占编辑区，按「属性 / 调用 / 能力」三段分开；不打开它，编辑区只有代码。

## 数据

```
<实例根>/                          run/
  config.json                     listen / admin_listen / shared_dir=shared
  .designer/state.json            工程登记表（id、名称、路径、单元数、active）
  .designer/preview/              预览进程的工作目录
  projects/
    <插件 id>/                    新建工程：目录名即插件 id（平台按目录名扫描）
      <插件 id>.uspp              工程文件：schema、name、units[]
      plugin.json                 插件清单，形态与入口以它为准
      main.go 或 page.html
      go.mod                      replace unionstudio => <相对或绝对 US 根>
      README.md .gitignore
      .designer/                  打包产物（.usp）、临时构建输出
  workspaces/
    <名称>/                       多单元工程：根下 .uspp + units/<id>/
  shared/plugins/                 本实例插件池
```

工程是普通目录，可以放在任意位置（「打开工程」支持绝对路径）。登记表只记引用，移除登记不删文件。

单元的目录名必须等于插件 id：平台按目录名扫描插件池，两者不一致装进去就认不出。入口文件（`main.go`）由构建器注入，页面里不可编辑，插件只写五个时态与 `Handle`。

## 请求流

**编辑**：`GET /file` 读文本（带 `mtime`）→ 浏览器改 → `PUT /file` 原子写（临时文件 + rename）。磁盘被外部改过、`base_mtime` 对不上回 409，由页面决定采用哪份。
**补全**：`POST /complete {content, offset}` → `codeintel.Complete`。offset 由浏览器给出，是 UTF-16 码元数；接口边界统一换算成字节偏移（`utf16ToByte`），否则中文注释会让补全落到错误位置。
**诊断**：`POST /diagnose` → 语法与语义检查 + `CheckUnit` 的清单交叉检查，合并成一份问题列表。
**构建**：`POST /build` → `go build -trimpath -buildvcs=false -o <entry> .`，`Dir=单元目录`、`GOWORK=off`、`GOFLAGS=-mod=mod`、180s 超时。
**运行**：`POST /run` → 补齐 `go.mod` 与入口 → 构建 → 在沙箱里起进程 → 页面通过 `/designer/preview/{ws}/{unit}/` 反代访问。
**调试**：`POST /debug` → 起带断点的 stdio 会话，`debug/action` 推进一步，`GET /debug` 拿快照。
**联调**：`POST /probe` → 注入环境 → 起进程 → 读握手 → 发请求 → 自动应答平台方法 → 收响应 → 结束进程 → 返回帧时间线。
**发布**：`POST /publish` → 打包成 `.usp`（zip 容器，只收运行期文件）。
**安装**：`POST /install` → 构建 → 打包 → `POST /api/plugins/install` → 常驻再启动服务 → 回查。

## 扩展点

- **新单元类型**：`designer.unitTypes()` 加一项，`scaffold` 加模板分支，`workspace.Unit` 的 `type` 天然可存。其余层不需要改。
- **新补全来源**：`codeintel.Build` 的包列表目前是写死的两处（`plugin`、`sdk`），因为它们是插件的公开契约；要扩到别的包，改这里即可，索引结构不区分来源。
- **新平台方法**：`probe.answerHost` 的 switch 是唯一处，平台加了方法就在这里补应答。

## 已知边界

- 高亮是词法级，不做语义着色；补全依赖文本模式识别接收者类型，变量名不在命名约定内时需要显式声明类型。
- 联调只走 stdio 一帧一问一答，不模拟常驻插件的长时间并发连接；心跳只用于确认常驻进程活着。
- 页面资源通过模块路由 `/designer/assets/{name}` 提供，不复用内核 `/assets/`（那是平台的样式与脚本）。