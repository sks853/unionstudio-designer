# UnionStudio Designer

面向 US（UnionStudio）插件开发的**工作台**。它本身是一个 US 产品：用 `platform.Run` 启动，向内核注册一个页面（`/p/designer`）与一组 `/api/designer/*` 接口，因此导航、主题、语言、插件池都直接复用宿主实例，不需要另起一套外壳。

目标是让"写插件"这件事尽量少离开界面：新建单元就有可编译的骨架，编辑时有基于 US 真实类型的补全，保存即诊断，点一下就能构建、拉起进程按协议跑一遍、再打包安装回本实例。

## 快速开始

```powershell
pwsh -File scripts\build.ps1        # 产物 bin\designer.exe
pwsh -File scripts\run.ps1          # 前台运行，实例根 run\
```

打开 <http://127.0.0.1:8500/p/designer>。首次启动会在 `run\workspaces\` 下建一个示例工作区与 `hello-probe` 单元；`run\config.json` 由程序首次运行时写入，共享目录固定为 `run\shared`，不会写用户主目录。

监听地址在 `run\config.json` 的 `admin_listen`（控制台）与 `listen`（对外服务）里；要让同网段的机器访问，把两处都改成这台机器的内网地址即可，例如：

```json
{ "admin_listen": "192.168.1.10:8500", "listen": "192.168.1.10:8501" }
```

`scripts\run.ps1` 不传参就沿用配置（传 `-Admin` / `-Listen` 才覆盖，`-Open` 自动开浏览器）。注意管理接口没有鉴权，绑到非回环地址只在可信网络里这么做。

## 目录

```
cmd\designer\        入口：定位 US 源码、注册页面与模块
internal\workspace\  工作区与单元（目录 + designer.workspace.json），路径越界防护
internal\scaffold\   按模板生成可构建单元（oneshot / service / page）
internal\codeintel\  AST 索引、补全、诊断、清单与代码的交叉校验
internal\probe\      按平台规则拉起插件、走完握手与请求、记录时间线
internal\buildx\     go build、打包 zip、安装到本实例
internal\designer\   HTTP 接口与状态装配
internal\ui\         页面片段、样式、脚本（go:embed）
scripts\             构建与运行脚本
docs\                架构与接口说明
```

`run\`（实例配置与数据）与 `bin\`（产物）都不入库。

## 工作区模型

- **工作区**是一个普通目录，靠 `designer.workspace.json` 自我描述，可以放在任何位置，也可以用"打开目录"接一个已有目录。
- **单元**放在 `units\<id>`，`plugin.json` 的 `id` 必须等于目录名——平台按目录名扫描插件，这条约束在创建时就成立。
- 工作区登记表存在实例根 `.designer\state.json`，id 由绝对路径 sha1 派生，移动目录不会串号。
- 所有文件访问都过 `SafeJoin`：拒绝绝对路径、盘符、`..` 与前缀逃逸。

单元类型目前有两种：`us-plugin`（有进程，oneshot / service）与 `us-page`（纯页面，`plugin.json` + `page.html`，不起进程）。类型只是 `unitTypes()` 里的一项，加新类型不需要动别处。

## 代码智能

索引在启动时解析 US 的 `platform/plugin` 与 `platform/plugin/sdk`（跳过测试文件），建立类型、字段、方法、函数、常量与 `US_*` 环境变量的表。补全据此工作：

- `req.` / `host.` / `plugin.` / `sdk.` 后的成员补全；
- `plugin.Response{` 内部补字段，已写过的字段不再出现；
- 标识符位置给关键字、本文件声明、当前函数参数与常用片段（`switchreq`、`okresp`、`errresp`、`hostlog`、`portenv`、`servestart`）。

诊断覆盖：语法错误、结构体未知字段、已知类型的未知成员、gofmt 不一致、`kind` 与 `sdk.Serve`/`ServeService` 形态不一致、缺 `"describe"` 分支；`CheckUnit` 再做清单层面的交叉校验（id 与目录名、entry 是否存在、service 是否有端口、代码里的 case 与 capabilities 是否对齐、端口是否真的从注入变量读取）。

编辑器是"透明 textarea 叠在高亮层上"的做法：补全、行号、诊断标记都是独立图层，没有引入构建链，也不需要语言服务器进程。

## 联调与安装

联调按平台规则注入环境变量（`US_MAGIC_COOKIE`、`US_TRANSPORT`、四个目录、`US_PORT_*`、`HUB_CFG_*`），启动插件后校验握手帧，再发一帧请求，并把宿主方法（`log.write`、`notify`、`progress.report`、`config.get`、`secret.get`、`download.*`）自动应答，全过程记成时间线。勾选"非法 cookie"可以验证插件是否会以退出码 3 拒绝启动。

安装走本实例的管理接口：`POST /api/plugins/install`（multipart），常驻插件再 `POST /api/plugins/{id}/service {"action":"start"}`，最后回查 `/api/plugins` 确认状态。

## 测试

```powershell
$env:GOWORK='off'; go test ./...
```

`internal/probe` 的用例会真的生成并编译一个最小插件再跑协议（`-short` 可跳过）；其余用例覆盖路径防护、工作区登记表、补全/诊断、清单生成。测试只写系统临时目录，结束即回收。

## 约定

- 只在工程目录内写文件；不修改 US 源码与其他工程。
- 版本管理只做本地提交，不 push、不加远程。
- `run\` 是运行期数据，删掉只会丢工作区索引，不会丢工作区本身（工作区在工作区目录里）。