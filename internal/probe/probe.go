// Package probe 是 US 插件协议的本地联调器：它按平台的规则拉起插件进程，
// 注入同一组环境变量，读握手、发请求、替宿主回帧，把整个过程录成一条时间线。
//
// 它与平台真实调用走同一套帧格式，所以"在这里能通过"就意味着"装进平台
// 也能通过"；反过来，握手不对、能力没声明、宿主调用超时，都会在时间线上
// 直接看到卡在哪一步。
package probe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"unionstudio/platform/plugin"
)

// Frame 是时间线上的一帧。Dir 为 in 表示平台→插件，out 表示插件→平台。
type Frame struct {
	Dir  string `json:"dir"`
	Kind string `json:"kind"` // handshake / request / host / heartbeat / response / error / stderr
	Text string `json:"text"`
	Note string `json:"note,omitempty"`
	AtMS int64  `json:"at_ms"`
}

// Result 是一次联调的结果。
type Result struct {
	OK          bool     `json:"ok"`
	HandshakeOK bool     `json:"handshake_ok"`
	ExitCode    int      `json:"exit_code"`
	Error       string   `json:"error,omitempty"`
	Frames      []Frame  `json:"frames"`
	Stderr      string   `json:"stderr,omitempty"`
	MS          int64    `json:"ms"`
	Heartbeats  int      `json:"heartbeats"`
	BadCookie   bool     `json:"bad_cookie,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}

// Options 是一次联调的输入。
type Options struct {
	Exe           string
	Dir           string // 临时根：tmp/data/log/shared 都在它下面
	Kind          string
	Op            string
	Args          string // JSON 文本
	Timeout       time.Duration
	HeartbeatWait time.Duration
	BadCookie     bool
	Ports         map[string]int
	Config        map[string]string
	PluginID      string
}

const maxLine = 16 << 20

// productName 联调时代入的产品身份，与设计器在正式平台里的名字保持一致。
const productName = "插件设计器"

// EnvFor 按平台规则拼出环境变量，并准备好四个目录与共享配置文件。
func EnvFor(o Options) ([]string, error) {
	dirs := map[string]string{
		"tmp":    filepath.Join(o.Dir, "tmp"),
		"data":   filepath.Join(o.Dir, "data"),
		"log":    filepath.Join(o.Dir, "log"),
		"shared": filepath.Join(o.Dir, "shared"),
		"cfg":    filepath.Join(o.Dir, "shared", "config"),
		"pool":   filepath.Join(o.Dir, "shared", "plugins"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	id := o.PluginID
	if id == "" {
		id = "probe"
	}
	cfgPath := filepath.Join(dirs["cfg"], id+".json")
	if o.Config != nil {
		raw, _ := json.MarshalIndent(o.Config, "", "  ")
		if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		_ = os.WriteFile(cfgPath, []byte("{}\n"), 0o644)
	}

	cookie := plugin.MagicCookie
	if o.BadCookie {
		// 故意给错的值：模拟"这个进程不是平台拉起来的"，插件应当拒绝并退出。
		cookie = "not-the-platform"
	}
	env := append(os.Environ(),
		plugin.EnvMagicCookie+"="+cookie,
		plugin.EnvTransport+"="+plugin.TransportStdio,
		plugin.EnvInstanceID+"=designer",
		plugin.EnvTmpDir+"="+dirs["tmp"],
		plugin.EnvDataDir+"="+dirs["data"],
		plugin.EnvLogDir+"="+dirs["log"],
		plugin.EnvSharedDir+"="+dirs["shared"],
		plugin.EnvConfigFile+"="+cfgPath,
		plugin.EnvPluginsDir+"="+dirs["pool"],
		// 设计器只有中文：联调也钉死中文，插件拿到的语言与它在正式平台里一致，
		// 不会出现"设计器里是中文、装到平台上变英文"这种只在联调里看不见的差异。
		plugin.EnvLang+"=zh",
		plugin.EnvProduct+"="+productName,
	)
	names := make([]string, 0, len(o.Ports))
	for name := range o.Ports {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		env = append(env, plugin.PortEnv(name)+"="+fmt.Sprint(o.Ports[name]))
	}
	if o.Config != nil {
		keys := make([]string, 0, len(o.Config))
		for k := range o.Config {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			env = append(env, "HUB_CFG_"+strings.ToUpper(k)+"="+o.Config[k])
			if strings.EqualFold(k, "token") {
				env = append(env, "HUB_TOKEN="+o.Config[k])
			}
		}
		if raw, err := json.Marshal(o.Config); err == nil {
			env = append(env, "HUB_CONFIG="+string(raw))
		}
	}
	return env, nil
}

// Run 执行一次联调。它不会返回 error：所有失败都写在 Result 里，
// 因为界面上需要的是"哪一步失败"，而不是一个笼统的错误。
func Run(parent context.Context, o Options) *Result {
	start := time.Now()
	res := &Result{Frames: []Frame{}}
	finish := func() *Result {
		res.MS = time.Since(start).Milliseconds()
		return res
	}

	if o.Timeout <= 0 || o.Timeout > 60*time.Second {
		o.Timeout = 10 * time.Second
	}
	if o.HeartbeatWait <= 0 {
		o.HeartbeatWait = 7 * time.Second
	}
	if o.Op == "" {
		o.Op = "describe"
	}
	env, err := EnvFor(o)
	if err != nil {
		res.Error = "准备沙箱目录失败: " + err.Error()
		return finish()
	}

	ctx, cancel := context.WithTimeout(parent, o.Timeout+o.HeartbeatWait+8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, o.Exe)
	cmd.Dir = o.Dir
	cmd.Env = env
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		res.Error = "打开 stdin 失败: " + err.Error()
		return finish()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		res.Error = "打开 stdout 失败: " + err.Error()
		return finish()
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		res.Error = "启动插件失败: " + err.Error()
		return finish()
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64<<10), maxLine)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	record := func(dir, kind, text, note string) {
		res.Frames = append(res.Frames, Frame{Dir: dir, Kind: kind, Text: text, Note: note, AtMS: time.Since(start).Milliseconds()})
	}
	send := func(v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err := stdin.Write(append(raw, '\n')); err != nil {
			return err
		}
		record("in", "request", string(raw), "发请求")
		return nil
	}
	reply := func(id, method string, ok bool, result any, code, message string) {
		out := map[string]any{"v": plugin.HostProtocol, "id": id, "ok": ok}
		if ok {
			if result == nil {
				result = map[string]any{}
			}
			out["result"] = result
		} else {
			out["error"] = map[string]any{"code": code, "message": message}
		}
		raw, _ := json.Marshal(out)
		_, _ = stdin.Write(append(raw, '\n'))
		record("in", "host", string(raw), "回宿主 "+method)
	}

	// 读一帧，最多等到 deadline。
	read := func(deadline time.Time) (string, bool) {
		select {
		case line, ok := <-lines:
			return line, ok
		case <-time.After(time.Until(deadline)):
			return "", false
		case <-ctx.Done():
			return "", false
		}
	}

	// 1. 握手：stdout 第一行必须是握手 JSON。
	line, ok := read(time.Now().Add(6 * time.Second))
	if !ok {
		res.Error = "6 秒内没有收到握手帧：进程可能没起来，或第一行写了日志"
		kill(cmd)
		collectStderr(&stderr, res)
		return finish()
	}
	record("out", "handshake", line, "握手帧")
	var hs plugin.Handshake
	if err := json.Unmarshal([]byte(line), &hs); err != nil {
		res.Error = "第一行不是 JSON：" + err.Error()
	} else if hs.CoreProtocolVersion != plugin.CoreProtocol || hs.ProtocolVersion != plugin.ProtocolVersion ||
		hs.Network != plugin.TransportStdio || hs.Protocol != plugin.ProtocolJSONFrames {
		res.Error = fmt.Sprintf("握手字段不符：CoreProtocolVersion=%d ProtocolVersion=%d Network=%q Protocol=%q",
			hs.CoreProtocolVersion, hs.ProtocolVersion, hs.Network, hs.Protocol)
	} else if hs.Mode != o.Kind {
		res.Error = fmt.Sprintf("握手申报的形态 %q 与 plugin.json 里的 %q 不一致", hs.Mode, o.Kind)
	} else {
		res.HandshakeOK = true
	}

	// 2. 错误 cookie：期望拒绝帧 + 退出码 3。
	if o.BadCookie {
		refused := false
		if strings.Contains(line, `"Error"`) {
			refused = true
		}
		if !refused {
			if l2, ok := read(time.Now().Add(2 * time.Second)); ok {
				record("out", "error", l2, "拒绝帧")
				refused = strings.Contains(l2, "bad magic cookie")
			}
		}
		code := waitExit(cmd, 3*time.Second)
		res.ExitCode = code
		res.OK = refused && code == plugin.ExitBadCookie
		res.BadCookie = true
		if res.OK {
			// 拒绝帧里本来就没有握手字段，别把“握手字段不符”当成错误挂在这里。
			res.Error = ""
			res.Warnings = append(res.Warnings, "非法 cookie 下按预期拒绝（退出码 3）")
		}
		if !res.OK {
			res.Error = fmt.Sprintf("非法 cookie 下应当输出拒绝帧并以退出码 %d 结束，实际退出码 %d", plugin.ExitBadCookie, code)
		}
		collectStderr(&stderr, res)
		return finish()
	}

	if !res.HandshakeOK {
		kill(cmd)
		collectStderr(&stderr, res)
		return finish()
	}

	// 3. 常驻插件先等心跳：平台就是靠它判断进程还活着的。
	if o.Kind == plugin.KindService {
		deadline := time.Now().Add(o.HeartbeatWait)
		for time.Now().Before(deadline) {
			l, ok := read(deadline)
			if !ok {
				break
			}
			if handled, stop := handleLine(l, res, record, reply); handled && stop {
				break
			}
		}
	}

	// 4. 发一帧业务请求，等最终响应。
	req := plugin.Request{V: plugin.ProtocolVersion, Op: o.Op}
	if o.Kind == plugin.KindService {
		req.ID = "d1"
	}
	if o.Args != "" {
		var raw json.RawMessage = []byte(o.Args)
		if !json.Valid(raw) {
			res.Error = "args 不是合法 JSON"
			kill(cmd)
			collectStderr(&stderr, res)
			return finish()
		}
		req.Args = raw
	}
	if err := send(req); err != nil {
		res.Error = "写请求失败: " + err.Error()
		kill(cmd)
		collectStderr(&stderr, res)
		return finish()
	}

	deadline := time.Now().Add(o.Timeout)
	for {
		l, ok := read(deadline)
		if !ok {
			if res.Error == "" {
				res.Error = fmt.Sprintf("%d 秒内没有收到最终响应帧", int(o.Timeout.Seconds()))
			}
			break
		}
		handled, stop := handleLine(l, res, record, reply)
		if stop {
			break
		}
		if !handled {
			// 普通日志行：记下来但不参与判定。
			record("out", "log", l, "非协议输出")
		}
	}

	_ = stdin.Close()
	res.ExitCode = waitExit(cmd, 3*time.Second)
	collectStderr(&stderr, res)
	if res.ExitCode != 0 && o.Kind == plugin.KindOneshot && res.OK {
		res.Warnings = append(res.Warnings, fmt.Sprintf("进程退出码 %d", res.ExitCode))
	}
	return finish()
}

// handleLine 处理插件的一行输出。返回 (是否协议帧, 是否遇到最终响应)。
func handleLine(line string, res *Result, record func(dir, kind, text, note string),
	reply func(id, method string, ok bool, result any, code, message string)) (bool, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return true, false
	}
	var frame map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &frame); err != nil {
		return false, false
	}
	if _, ok := frame["event"]; ok {
		res.Heartbeats++
		record("out", "heartbeat", trimmed, "心跳")
		return true, false
	}
	if h, ok := frame["host"]; ok {
		var method string
		_ = json.Unmarshal(h, &method)
		id := "h0"
		if v, ok := frame["id"]; ok {
			_ = json.Unmarshal(v, &id)
		}
		record("out", "host", trimmed, "宿主调用 "+method)
		answerHost(id, method, reply)
		return true, false
	}
	if _, ok := frame["ok"]; ok {
		var out plugin.Response
		_ = json.Unmarshal([]byte(trimmed), &out)
		res.OK = out.OK
		if !out.OK {
			res.Error = out.Error
			if res.Error == "" {
				res.Error = "插件返回了 ok=false，没有给出原因"
			}
		}
		record("out", "response", trimmed, "最终响应")
		return true, true
	}
	if _, ok := frame["Error"]; ok {
		res.Error = strings.TrimSpace(string(frame["Error"]))
		record("out", "error", trimmed, "拒绝帧")
		return true, true
	}
	return false, false
}

// answerHost 按方法给出一个合理的最小回复；未实现的明确回 UNSUPPORTED，
// 这样插件作者能看到"这个联调器不替你假装成功"。
func answerHost(id, method string, reply func(id, method string, ok bool, result any, code, message string)) {
	switch method {
	case "log.write", "notify", "progress.report":
		reply(id, method, true, map[string]any{}, "", "")
	case "config.get":
		reply(id, method, true, map[string]any{"values": map[string]string{}}, "", "")
	case "secret.get":
		reply(id, method, true, map[string]any{"value": "designer-secret"}, "", "")
	case "download.enqueue", "download.status", "download.list":
		reply(id, method, true, map[string]any{"id": "d-probe", "state": "queued", "items": []any{}}, "", "")
	case "download.cancel":
		reply(id, method, true, map[string]any{}, "", "")
	case "plugin.set_enabled", "plugin.remove":
		reply(id, method, false, nil, "FORBIDDEN", "联调器不允许改其它插件的启停")
	case "plugin.list":
		// 联调只跑当前这一个插件，池子是空的；如实说空，别编一个假邻居。
		reply(id, method, true, map[string]any{"items": []any{}}, "", "")
	case "plugin.call":
		reply(id, method, false, nil, "UNSUPPORTED", "联调里只有当前插件在跑，调不到别的插件；要验调用就把它装进平台再试")
	case "i18n.get":
		reply(id, method, true, map[string]any{"lang": "zh", "languages": []string{"zh"}}, "", "")
	default:
		reply(id, method, false, nil, "UNSUPPORTED", "联调器没有实现宿主方法 "+method)
	}
}

func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	_, _ = cmd.Process.Wait()
}

func waitExit(cmd *exec.Cmd, d time.Duration) int {
	done := make(chan int, 1)
	go func() {
		err := cmd.Wait()
		if err == nil {
			done <- 0
			return
		}
		if ee, ok := err.(*exec.ExitError); ok {
			done <- ee.ExitCode()
			return
		}
		done <- -1
	}()
	select {
	case code := <-done:
		return code
	case <-time.After(d):
		kill(cmd)
		return -1
	}
}

func collectStderr(buf *bytes.Buffer, res *Result) {
	if buf.Len() == 0 {
		return
	}
	s := buf.String()
	if len(s) > 4096 {
		s = "…" + s[len(s)-4096:]
	}
	res.Stderr = s
}

func hideWindow(cmd *exec.Cmd) {
	if runtime.GOOS == "windows" {
		// 不弹控制台窗口：联调面板里看 stderr 就够了。
		cmd.SysProcAttr = sysProcAttr()
	}
}
