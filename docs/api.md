# 接口

所有接口挂在**管理面**（默认 `127.0.0.1:8500`），`/api/designer/*` 不对外网服务暴露。请求与响应都是 JSON；失败时返回非 2xx 与 `{"error":{"code":"...","message":"..."}}`。

工作区与单元用两个查询参数定位：`ws=<工作区 id>`、`unit=<单元 id>`。

## 状态与工作区

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/designer/state` | 一次性给出工作区列表、当前工作区与单元、索引统计、US 根、Go 版本、本实例插件池 |
| POST | `/api/designer/workspaces` | `{name}` 新建并登记 |
| POST | `/api/designer/workspaces/open` | `{path}` 登记一个已有目录（相对 `run/projects` 或绝对路径） |
| POST | `/api/designer/workspaces/active` | `{id}` 切换当前工作区 |
| POST | `/api/designer/workspaces/remove` | `{id}` 只摘登记，不删目录 |

`state` 里的单元视图：`{id, label, type, kind, exists, issues}`；`kind` 来自清单，`issues` 是该单元清单层面的问题数，用来在单元栏直接标红。入口文件名不进载荷：它在清单里，构建与运行都以清单为准。

## 单元

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/designer/units` | `{ws, type, kind, id, name}` 生成完整骨架 |
| DELETE | `/api/designer/units?ws&unit&confirm=<unit>` | 删除单元；`confirm` 必须等于 `unit` |

`type` 取 `us-plugin` / `us-page`；`kind` 取 `oneshot` / `service`（页面单元忽略）。`id` 需匹配 `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`，同时作为目录名。

## 文件

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/designer/tree?ws&unit` | 扁平文件列表 `{entries:[{path,dir,size}]}` |
| GET | `/api/designer/file?ws&unit&path` | 读文本，返回 `{path, content, language, editable}` |
| PUT | `/api/designer/file` | `{ws, unit, path, content}` 原子写 |
| POST | `/api/designer/file` | `{ws, unit, op:"new"\|"rename"\|"delete", path, to}` |

只允许编辑文本类文件（`.go .json .md .html .css .js .txt .yaml .yml .mod .sum .gitignore .toml .xml .sh .ps1 .svg` 等），二进制会返回错误而不是乱码。

## 清单

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/designer/manifest?ws&unit` | 解析后的清单、缺失字段、交叉检查问题 |
| PUT | `/api/designer/manifest` | `{ws, unit, manifest}` 写回 `plugin.json`（保留其余字段） |

GET 返回 `{ok, manifest, issues, ops}`；`ops` 是代码里 `switch req.Op` 的 case 列表，前端用它填联调的下拉选项。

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

打包只收运行期文件：`plugin.json`、`entry`、`page.html` / `README.md` / `LICENSE`，以及 `assets static web public templates pages` 这些目录。zip 是扁平结构，平台安装接口按包根读清单。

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

`GET /designer/assets/{name}` 提供页面自己的 `designer.js` 与 `designer.css`（`go:embed`），`Cache-Control: no-cache`。