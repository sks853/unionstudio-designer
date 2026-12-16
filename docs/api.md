# 接口

所有接口挂在**管理面**（默认 `127.0.0.1:8500`），`/api/designer/*` 不对外网服务暴露。请求与响应都是 JSON；失败时返回非 2xx 与 `{"error":{"code":"...","message":"..."}}`。

工作区与单元用两个查询参数定位：`ws=<工作区 id>`、`unit=<单元 id>`。工作区 id 形如 `ws-32da28ad`，由工程目录路径算出；单元 id 就是插件 id。

## 状态

`GET /api/designer/state`

| 字段 | 说明 |
| --- | --- |
| `root` | 设计器根目录（`run`） |
| `version` / `commit` | 设计器版本与提交 |
| `us_root` | 编译时校验过的内核源码根 |
| `go` / `go_error` | Go 版本；取不到时给 `go_error` |
| `active` | 当前工作区 id |
| `workspaces[]` | 工作区视图：`{id, path, name, exists, units[]}` |
| `workspaces[].units[]` | 单元视图：`{id, dir, type, label, manifest, kind, exists, issues}` |
| `types[]` | 可建的单元类型：`{id, label, hint, kinds}` |
| `plugins_root` | 本实例插件目录 |
| `admin` | 管理面监听地址 |
| `page` | 页面地址（`/p/designer`） |
| `boot_error` | 首启自检没通过时的原因 |
| `index` | 索引状态：`{root, err, files, stats, pkgs}` |

`kind` 取自 `plugin.json`；一次性但没写 `entry` 的单元给 `page`。`issues` 只统计 `error` 与 `warn`，`hint` 不计——例如「还没构建」不该让卡片标红。顶层没有 `unit` 字段，当前单元从 `workspaces[].units[]` 里按 `active` 找。

## 工程

| 方法 | 路径 | 请求 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/designer/projects` | `{name, id, type, kind}` | 一步建工程：工作区 + 插件骨架，并设为当前 |
| POST | `/api/designer/workspaces` | `{name}` | 只建空工作区，落在 `run/workspaces/<name>` |
| POST | `/api/designer/workspaces/open` | `{path}` | 登记已有工程；也可直接给 `.uspp` 文件 |
| POST | `/api/designer/workspaces/active` | `{id}` | 切换当前工作区 |
| POST | `/api/designer/workspaces/remove` | `{id}` | 只摘登记，不删目录；先收掉该工程下的预览进程 |
| POST | `/api/designer/reveal` | `{ws, unit}` | 在系统文件管理器里打开单元目录 |

`projects` 把工作区与插件合成一步：插件建失败时把空工作区摘掉。目录名等于插件 id（平台按目录名扫描），显示名记在 `.uspp` 里。`type` 取 `us-plugin` / `us-page`。

`open` 的 `path` 可以是绝对路径，也可以相对实例根或 `run/projects`；目录里没有 `.uspp` 但带 `plugin.json` 时按插件工程收编。已登记过的目录直接返回 `{existing:true}`，不会多出一张卡片。

## 单元

| 方法 | 路径 | 请求 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/designer/units` | `{ws, type, kind, id, name}` | 在已有工程里加一个单元，落 `units/<id>` |
| DELETE | `/api/designer/units?ws&unit&confirm=<unit>` | — | 删除单元目录；`confirm` 必须等于 `unit` |

`type` 取 `us-plugin` / `us-page`；`kind` 取 `oneshot` / `service`，页面单元忽略。`id` 需匹配 `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`。删除是唯一会动插件文件的操作，所以要求确认串。

## 文件

| 方法 | 路径 | 请求 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/designer/tree?ws&unit` | — | `{root, entries:[{path,dir,size}]}`，扁平列表 |
| GET | `/api/designer/fs?path=&mode=dir` | — | 浏览磁盘目录，给「打开工程」的目录选择器用 |
| GET | `/api/designer/file?ws&unit&path` | — | `{path, content, language, editable, size, mtime}` |
| PUT | `/api/designer/file` | `{ws, unit, path, content, base_mtime}` | 原子写 |
| POST | `/api/designer/file` | `{ws, unit, op, path, to}` | `op` 取 `new` / `rename` / `delete` / `mkdir` |

读接口返回的 `mtime` 是纳秒时间戳字符串，保存时原样回传成 `base_mtime`。磁盘被外部程序改过、`mtime` 对不上时回 `409` 与 `{content, mtime}`（磁盘现状），由页面决定采用哪份。只允许编辑文本类文件（`.go .json .md .html .css .js .txt .yaml .yml .mod .sum .gitignore .toml .xml .sh .ps1 .svg` 等）；入口文件由构建器注入，`editable=false`，写它回 `403 entry_owned`。

## plugin.json

工程文件（`<工程目录名>.uspp`）打开后，编辑区就是这个工程的一份配置页：文件树顶上那一行代表它，读写的是插件清单 `plugin.json`，页内按「属性 / 调用 / 能力」三段分开。写代码时这一页不存在。

| 方法 | 路径 | 请求 | 响应 |
| --- | --- | --- | --- |
| GET | `/api/designer/manifest?ws&unit` | — | `{ok, manifest, issues, ops, stamp}` |
| PUT | `/api/designer/manifest` | `{ws, unit, manifest}` | `{ok, manifest}` |

`manifest` 是解析后的清单；`issues` 是交叉检查问题（`{level, source, path, line, col, message, hint}`）；`ops` 是代码里 `switch req.Op` 的 case 列表，前端用它填联调与调试的下拉项；`stamp` 是清单文件的修改时间，页面靠它判断磁盘有没有被别人改过，变了就自动重读，不需要按钮。保存前用平台自己的解析器验一遍，再按两空格缩进重排落盘。

## 智能

| 方法 | 路径 | 请求 | 响应 |
| --- | --- | --- | --- |
| POST | `/api/designer/complete` | `{ws, unit, path, content, offset}` | `{items:[{label,kind,detail,doc,insert}], context, word}` |
| POST | `/api/designer/diagnose` | `{ws, unit, path, content}` | `{issues:[{level,source,path,line,col,message,hint}]}` |

`offset` 以 UTF-16 码元计（浏览器的 `selectionStart` 语义），服务端换算出字节偏移再查 AST。`kind` 取 `field/method/func/type/const/var/keyword/snippet`。

## 构建与安装

| 方法 | 路径 | 请求 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/designer/build` | `{ws, unit}` | `{ok, output, ms, exe, error}` |
| POST | `/api/designer/publish` | `{ws, unit}` | `{ok, build, package:{path,size}, error}` |
| POST | `/api/designer/install` | `{ws, unit}` | 构建 → 打包 → 安装 → 回查 `{ok, install, plugin, service_error}` |

发布产物是 `.usp`：只收运行期文件——`plugin.json`、`entry`、`page.html` / `README.md` / `LICENSE`，以及 `assets static web public templates pages` 这些目录。包是扁平的，平台安装接口按包根读清单。

## 运行与调试

| 方法 | 路径 | 请求 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/designer/run?ws&unit` | — | 预览状态，没跑时 `{running:false, status:"idle"}` |
| POST | `/api/designer/run` | `{ws, unit, debug}` | 先构建再在沙箱里拉起预览 |
| POST | `/api/designer/run/stop` | `{ws, unit}` | 停预览 |
| POST | `/api/designer/debug` | `{ws, unit, breakpoints, op, args}` | 起调试会话；`breakpoints` 形如 `{"main.go":[12]}` |
| GET | `/api/designer/debug?ws&unit` | — | 当前调试快照 |
| POST | `/api/designer/debug/action` | `{ws, unit, action}` | `action` 取 `continue` / `next` / `step` / `out` / `pause` / `stop` |

运行状态字段：`{running, status, debug, pid, port, ports, started_ms, exe, error, exit_code, heartbeats, logs, frames, locations}`；服务型插件真有端口时才给 `url`。`frames` 是插件与平台之间的通信帧，`locations` 是日志里能跳回源码的位置。纯页面插件没有进程，起运行会直接返回 `ok:false` 与原因。

`POST /api/designer/run` 会先补齐 `go.mod` 与入口文件，入口里有手写 `main` 时直接拒绝——入口归构建器。

预览进程的面板地址是 `/designer/preview/{ws}/{unit}/`，由设计器反代到预览端口，所以面板里可以直接内嵌。

## 联调

`POST /api/designer/probe`

```json
{
  "ws": "ws-32da28ad",
  "unit": "hello-probe",
  "op": "describe",
  "args": "{\"text\":\"hi\"}",
  "bad_cookie": false,
  "timeout_sec": 30,
  "heartbeat_sec": 8
}
```

响应 `{ok, result:{ok, handshake_ok, exit_code, error, ms, heartbeats, frames, stderr}}`，`frames` 按时间排列：

```json
{"dir":"out","kind":"handshake","at_ms":114,"text":"{\"CoreProtocolVersion\":1,...}"}
{"dir":"in","kind":"request","at_ms":115,"note":"发请求","text":"{\"v\":1,\"op\":\"describe\"}"}
{"dir":"out","kind":"response","at_ms":115,"note":"最终响应","text":"{\"ok\":true,...}"}
```

`kind` 取 `handshake / request / host / heartbeat / response / error / log`。`bad_cookie=true` 时故意注入错误 cookie，期望插件以退出码 3 拒绝，用于验证握手门禁。

## 静态资源

`GET /designer/assets/{name}` 提供页面自己的 `designer.js`、`designer.css` 及其余 `go:embed` 资源；自己没带的（资源管理器、文件选择器）向平台借同一份，`Cache-Control: no-cache`。