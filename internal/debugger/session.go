package debugger

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"unionstudio/platform/plugin"

	"unionstudiodesigner/internal/scaffold"
)

// Frame 是调用栈里的一帧，Path 已换成工程内的相对路径。
type Frame struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// Var 是「本地变量」里的一项，Value 是调试器给的展示文本。
type Var struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

// Line 是控制台的一行：Seq 只增不减，界面据此做「清空显示」而不影响后端。
type Line struct {
	Seq  int64  `json:"seq"`
	At   int64  `json:"at"`
	Text string `json:"text"`
}

// Snapshot 是界面轮询用的整体状态。
//
// Proc 是被调试进程自己的 stdout/stderr——插件打印什么就在这里，
// 与平台日志是否开启没有任何关系；Dbg 是调试器这一侧的话：起停、
// 端口、断点是否真的命中、DAP 的报错。两者不能混：混在一起，
// 用户分不清「我的程序说了什么」和「调试器说了什么」。
type Snapshot struct {
	Status   string   `json:"status"` // starting / running / stopped / exited / failed
	Reason   string   `json:"reason,omitempty"`
	Phase    string   `json:"phase,omitempty"`
	ThreadID int      `json:"thread_id,omitempty"`
	Frames   []Frame  `json:"frames"`
	Vars     []Var    `json:"vars"`
	Proc     []Line   `json:"proc"`
	Dbg      []Line   `json:"dbg"`
	LastSeq  int64    `json:"last_seq"`
	Error    string   `json:"error,omitempty"`
	Entry    string   `json:"entry,omitempty"`
	Dir      string   `json:"dir,omitempty"`
	StartedMS int64   `json:"started_ms"`
	Debugger  string  `json:"debugger,omitempty"`
	// Endpoint 是 DAP 的监听地址，PID 是调试器进程号：没有这两个，
	// 用户没法自己用别的客户端接上去，也没法在任务管理器里找到它。
	Endpoint string `json:"endpoint,omitempty"`
	PID      int    `json:"pid,omitempty"`
}

// StartOptions 起一次调试需要的东西。
type StartOptions struct {
	Key      string // 工作区|单元
	UnitDir  string // 工程里的单元目录（源码所在）
	Manifest *plugin.Manifest
	USRoot   string
	GoBin    string
	Sandbox  string
	DLV      string
	Breakpoints map[string][]int // 相对路径 → 行号
	Op       string
	Args     string
}

type session struct {
	key     string
	unitDir string
	dir     string // 调试副本
	entry   string
	exe     string

	cmd *exec.Cmd
	cli *dapClient

	initOnce sync.Once
	initCh   chan struct{}
	closed   bool

	mu     sync.Mutex
	status string
	reason string
	phase  string
	thread int
	frames []Frame
	vars   []Var
	// proc 与 dbg 是两个独立控制台，各自按 seq 递增；上限各 800 行。
	proc []Line
	dbg  []Line
	seq  int64

	errMsg   string
	start    int64
	debugg   string
	endpoint string
	pid      int
}

func (s *session) set(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func (s *session) snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	proc := make([]Line, len(s.proc))
	copy(proc, s.proc)
	dbg := make([]Line, len(s.dbg))
	copy(dbg, s.dbg)
	fr := make([]Frame, len(s.frames))
	copy(fr, s.frames)
	vs := make([]Var, len(s.vars))
	copy(vs, s.vars)
	return Snapshot{
		Status: s.status, Reason: s.reason, Phase: s.phase, ThreadID: s.thread,
		Frames: fr, Vars: vs, Proc: proc, Dbg: dbg, LastSeq: s.seq,
		Error: s.errMsg, Entry: s.entry, Dir: s.dir, StartedMS: s.start, Debugger: s.debugg,
		Endpoint: s.endpoint, PID: s.pid,
	}
}

// logProc 记一行被调试进程自己的输出。
func (s *session) logProc(text string) { s.logInto(true, text) }

// logDbg 记一行调试器这一侧的输出与结论。
func (s *session) logDbg(text string) { s.logInto(false, text) }

func (s *session) logInto(proc bool, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	now := time.Now().UnixMilli()
	s.set(func() {
		for _, ln := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			if strings.TrimSpace(ln) == "" {
				continue
			}
			s.seq++
			line := Line{Seq: s.seq, At: now, Text: ln}
			if proc {
				s.proc = append(s.proc, line)
				if len(s.proc) > 800 {
					s.proc = s.proc[len(s.proc)-800:]
				}
			} else {
				s.dbg = append(s.dbg, line)
				if len(s.dbg) > 800 {
					s.dbg = s.dbg[len(s.dbg)-800:]
				}
			}
		}
	})
}

// setPhase 更新「正在做什么」：构建、起调试器、等就绪，界面据此显示进度。
func (s *session) setPhase(p string) {
	s.set(func() { s.phase = p })
}

// handleEvent 在 DAP 读线程里被调：只做状态记录，取栈这类请求另开 goroutine。
func (s *session) handleEvent(m dapMsg) {
	switch m.Event {
	case "initialized":
		s.initOnce.Do(func() { close(s.initCh) })
	case "stopped":
		reason, _ := m.Body["reason"].(string)
		thread := intOf(m.Body["threadId"])
		s.set(func() {
			s.status = "stopped"
			s.reason = reason
			if thread > 0 {
				s.thread = thread
			}
		})
		go s.refresh(thread)
	case "output":
		txt, _ := m.Body["output"].(string)
		if strings.Contains(txt, "Type 'dlv help'") {
			return
		}
		// category 区分来源：stdout/stderr 是被调试程序自己说的，
		// console/telemetry 是调试器适配器说的，不该混进进程输出。
		cat, _ := m.Body["category"].(string)
		if cat == "" || cat == "stdout" || cat == "stderr" {
			s.logProc(txt)
		} else {
			s.logDbg(txt)
		}
	case "exited":
		code := intOf(m.Body["exitCode"])
		s.set(func() {
			s.status = "exited"
			if code != 0 {
				s.reason = fmt.Sprintf("退出码 %d", code)
			}
		})
		s.logDbg(fmt.Sprintf("被调试程序退出，退出码 %d", code))
	case "terminated":
		s.set(func() {
			if s.status != "failed" {
				s.status = "exited"
			}
		})
	}
}

func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// refresh 拉一次调用栈与顶层帧的本地变量。
func (s *session) refresh(thread int) {
	if thread <= 0 {
		thread = 1
	}
	resp, err := s.cli.request("stackTrace", map[string]any{"threadId": thread, "startFrame": 0, "levels": 20}, 8*time.Second)
	if err != nil {
		s.logDbg("取调用栈失败：" + err.Error())
		return
	}
	raw, _ := resp.Body["stackFrames"].([]any)
	frames := make([]Frame, 0, len(raw))
	for _, it := range raw {
		fm, _ := it.(map[string]any)
		if fm == nil {
			continue
		}
		src, _ := fm["source"].(map[string]any)
		path, _ := src["path"].(string)
		fr := Frame{
			ID: intOf(fm["id"]), Name: strOf(fm["name"]),
			Path: s.relPath(path), Line: intOf(fm["line"]), Column: intOf(fm["column"]),
		}
		frames = append(frames, fr)
	}
	var vars []Var
	if len(frames) > 0 {
		vars = s.fetchVars(frames[0].ID)
	}
	s.set(func() {
		s.frames = frames
		s.vars = vars
	})
	// 每次停下来在调试器控制台留一行「停在哪、为什么停」，
	// 单步追问题时不必回头对照界面。
	s.mu.Lock()
	reason := s.reason
	s.mu.Unlock()
	if len(frames) > 0 {
		why := reason
		switch reason {
		case "breakpoint":
			why = "断点"
		case "step":
			why = "单步"
		case "pause":
			why = "手动暂停"
		}
		if why == "" {
			why = "暂停"
		}
		s.logDbg(fmt.Sprintf("停在 %s:%d · %s（%s）", frames[0].Path, frames[0].Line, frames[0].Name, why))
	}
}

func (s *session) fetchVars(frameID int) []Var {
	resp, err := s.cli.request("scopes", map[string]any{"frameId": frameID}, 8*time.Second)
	if err != nil {
		return nil
	}
	scopes, _ := resp.Body["scopes"].([]any)
	var ref int
	for _, it := range scopes {
		sc, _ := it.(map[string]any)
		if sc == nil {
			continue
		}
		name := strOf(sc["name"])
		if strings.Contains(strings.ToLower(name), "local") || strings.Contains(name, "本地") {
			ref = intOf(sc["variablesReference"])
			break
		}
	}
	if ref == 0 && len(scopes) > 0 {
		first, _ := scopes[0].(map[string]any)
		ref = intOf(first["variablesReference"])
	}
	if ref == 0 {
		return nil
	}
	vr, err := s.cli.request("variables", map[string]any{"variablesReference": ref}, 8*time.Second)
	if err != nil {
		return nil
	}
	list, _ := vr.Body["variables"].([]any)
	out := make([]Var, 0, len(list))
	for _, it := range list {
		vm, _ := it.(map[string]any)
		if vm == nil {
			continue
		}
		out = append(out, Var{Name: strOf(vm["name"]), Type: strOf(vm["type"]), Value: strOf(vm["value"])})
	}
	return out
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// relPath 把调试副本里的绝对路径换回工程内相对路径；对不上就保留原样。
func (s *session) relPath(p string) string {
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if r, err := filepath.Rel(filepath.Clean(s.dir), clean); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return p
}

// preLaunchBreakpoints 在放开程序之前把断点交给调试器。
//
// dlv 收到 launch 就会把程序放跑；等 initialized 事件再设断点，意味着
// 启动阶段那几行可能已经执行过去了——「断点偶尔不生效」就是这么来的。
// DAP 允许在 launch 之前设断点，这里就先交一遍，后面再补一遍确保一致。
func (s *session) preLaunchBreakpoints(bps map[string][]int) {
	if len(bps) == 0 {
		return
	}
	ok, bad := 0, 0
	for rel, lines := range bps {
		if len(lines) == 0 {
			continue
		}
		list := make([]any, 0, len(lines))
		for _, ln := range lines {
			list = append(list, map[string]any{"line": ln})
		}
		_, err := s.cli.request("setBreakpoints", map[string]any{
			"source":      map[string]any{"path": filepath.Join(s.dir, filepath.FromSlash(rel))},
			"breakpoints": list,
		}, 8*time.Second)
		if err != nil {
			bad++
			continue
		}
		ok++
	}
	if ok > 0 {
		s.logDbg(fmt.Sprintf("已在启动前预置断点：%d 个文件", ok))
	}
	if bad > 0 {
		s.logDbg(fmt.Sprintf("启动前预置断点失败 %d 个文件（启动后会再设一次）", bad))
	}
}

// setBreakpoints 在程序已放开后再设一遍，并把「不会命中」的断点直接说出来。
func (s *session) setBreakpoints(bps map[string][]int) {
	total, missed := 0, 0
	for rel, lines := range bps {
		if len(lines) == 0 {
			continue
		}
		list := make([]any, 0, len(lines))
		for _, ln := range lines {
			list = append(list, map[string]any{"line": ln})
		}
		args := map[string]any{
			"source":      map[string]any{"path": filepath.Join(s.dir, filepath.FromSlash(rel))},
			"breakpoints": list,
		}
		resp, err := s.cli.request("setBreakpoints", args, 8*time.Second)
		if err != nil {
			s.logDbg("设置断点失败 " + rel + ": " + err.Error())
			continue
		}
		got, _ := resp.Body["breakpoints"].([]any)
		for i, it := range got {
			bm, _ := it.(map[string]any)
			if bm == nil {
				continue
			}
			total++
			line := intOf(bm["line"])
			if line == 0 && i < len(lines) {
				line = lines[i]
			}
			// 调试器说没命中，那就是不会有第二次机会：现在说出来，
			// 比用户跑到退出还以为自己设了断点强。
			if v, ok := bm["verified"].(bool); ok && !v {
				missed++
				s.logDbg(fmt.Sprintf("断点不会命中：%s:%d（该行没有可执行的代码）", rel, line))
			}
		}
	}
	if total == 0 {
		s.logDbg("没有断点：程序会一直跑到结束，可以在行号上点一下再重试")
		return
	}
	s.logDbg(fmt.Sprintf("断点已交给调试器：%d 个，其中不会命中 %d 个", total, missed))
}

func (s *session) action(name string) error {
	if s.cli == nil {
		return fmt.Errorf("调试还在启动，等它停在断点再操作")
	}
	thread := 1
	s.mu.Lock()
	if s.thread > 0 {
		thread = s.thread
	}
	s.mu.Unlock()
	var cmd string
	switch name {
	case "continue":
		cmd = "continue"
	case "next", "over":
		cmd = "next"
	case "step", "in":
		cmd = "stepIn"
	case "out":
		cmd = "stepOut"
	case "pause":
		cmd = "pause"
	default:
		return fmt.Errorf("不认识的动作 %s", name)
	}
	if _, err := s.cli.request(cmd, map[string]any{"threadId": thread}, 8*time.Second); err != nil {
		return err
	}
	if cmd != "pause" {
		s.set(func() { s.status = "running"; s.reason = "" })
	}
	return nil
}

func (s *session) stop() {
	s.set(func() { s.closed = true })
	if s.cli != nil {
		_, _ = s.cli.request("disconnect", map[string]any{"terminateDebuggee": true}, 3*time.Second)
		s.cli.close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
	}
	s.set(func() { s.status = "exited"; s.phase = "" })
	s.logDbg("调试会话已停止")
}

// Manager 管理每个工程单元最多一个调试会话。
type Manager struct {
	mu       sync.Mutex
	sessions map[string]*session
}

func NewManager() *Manager { return &Manager{sessions: map[string]*session{}} }

// Snapshot 取某个键的状态；没有会话时返回 idle。
func (m *Manager) Snapshot(key string) Snapshot {
	m.mu.Lock()
	s := m.sessions[key]
	m.mu.Unlock()
	if s == nil {
		return Snapshot{Status: "idle", Frames: []Frame{}, Vars: []Var{}, Proc: []Line{}, Dbg: []Line{}}
	}
	return s.snapshot()
}

func (m *Manager) Start(o StartOptions) (Snapshot, error) {
	if o.Sandbox == "" {
		return Snapshot{}, fmt.Errorf("缺少调试沙箱目录")
	}
	if o.Manifest == nil || o.Manifest.Entry == "" {
		return Snapshot{}, fmt.Errorf("纯页面插件没有进程，不用调试")
	}
	dlv := findDLV(o.DLV)
	if dlv == "" {
		return Snapshot{}, fmt.Errorf("找不到调试器 dlv：放到实例的 .tools\\dlv.exe，或装进 PATH")
	}
	o.DLV = dlv

	// 已经有一场在跑就别重开：用户连点「开始调试」不该把已停住的现场冲掉。
	m.mu.Lock()
	if cur := m.sessions[o.Key]; cur != nil {
		st := cur.snapshot().Status
		if st == "starting" || st == "running" || st == "stopped" {
			m.mu.Unlock()
			return cur.snapshot(), nil
		}
	}
	m.mu.Unlock()
	m.Stop(o.Key)

	s := &session{
		key: o.Key, unitDir: o.UnitDir, dir: pickDir(o.Sandbox, o.Key),
		entry: o.Manifest.Entry, initCh: make(chan struct{}), status: "starting",
		start: time.Now().UnixMilli(), debugg: "dlv dap · " + dlv,
	}
	m.mu.Lock()
	m.sessions[o.Key] = s
	m.mu.Unlock()
	// 构建调试副本要几秒到几十秒：先让请求返回，界面看得到「启动中」，不是干等。
	go func() {
		if err := s.boot(o); err != nil {
			s.set(func() {
				// 程序已经停下来时，后面的小错不该把「已暂停」改写成「失败」。
				if s.status == "starting" {
					s.status = "failed"
					s.errMsg = err.Error()
				}
				s.phase = ""
			})
		}
	}()
	return s.snapshot(), nil
}

func (s *session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// boot 在后台完成：复制副本 → 生成调试入口 → 带调试信息构建 → 拉起 dlv。
func (s *session) boot(o StartOptions) error {
	begin := time.Now()
	s.setPhase("准备调试副本")
	if err := prepare(o, s); err != nil {
		s.logDbg("调试没起来：" + err.Error())
		return err
	}
	s.logDbg(fmt.Sprintf("调试副本已编好，用时 %d 毫秒", time.Since(begin).Milliseconds()))
	if s.isClosed() {
		_ = os.RemoveAll(s.dir)
		return nil
	}
	if err := s.launch(o); err != nil {
		s.logDbg("调试没起来：" + err.Error())
		return err
	}
	if s.isClosed() {
		s.stop()
	}
	return nil
}

func (m *Manager) Action(key, name string) (Snapshot, error) {
	m.mu.Lock()
	s := m.sessions[key]
	m.mu.Unlock()
	if s == nil {
		return Snapshot{Status: "idle"}, fmt.Errorf("还没有调试会话")
	}
	if name == "stop" {
		s.stop()
		return s.snapshot(), nil
	}
	if err := s.action(name); err != nil {
		return s.snapshot(), err
	}
	return s.snapshot(), nil
}

func (m *Manager) Stop(key string) {
	m.mu.Lock()
	s := m.sessions[key]
	delete(m.sessions, key)
	m.mu.Unlock()
	if s != nil {
		s.stop()
	}
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	list := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.sessions = map[string]*session{}
	m.mu.Unlock()
	for _, s := range list {
		s.stop()
	}
}

func findDLV(hint string) string {
	if hint != "" {
		if st, err := os.Stat(hint); err == nil && !st.IsDir() {
			return hint
		}
	}
	if p, err := exec.LookPath("dlv"); err == nil {
		return p
	}
	return ""
}

// pickDir 先清掉上次的副本再复用目录；旧进程还占着文件时换一个带时间戳的目录，
// 不让一次残留把整个调试入口堵死。
func pickDir(sandbox, key string) string {
	base := filepath.Join(sandbox, sanitize(key))
	if err := os.RemoveAll(base); err == nil {
		return base
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix()%100000)
}

// prepare 把工程复制进沙箱，换入口为「注入一帧」的调试入口，再编一份带调试信息的 exe。
func prepare(o StartOptions, s *session) error {
	dir := s.dir
	if err := copyUnit(o.UnitDir, dir); err != nil {
		return fmt.Errorf("复制调试副本失败: %w", err)
	}
	if err := scaffold.EnsureGoMod(dir, o.Manifest.ID, o.USRoot); err != nil {
		return err
	}
	mode := plugin.KindOneshot
	if o.Manifest.Kind == plugin.KindService {
		mode = plugin.KindService
	}
	mainSrc := fmt.Sprintf(`// 由 UnionStudioDesigner 生成：调试入口，注入一帧请求后进入插件代码。
package main

import (
	"io"
	"os"
	"strings"

	"unionstudio/platform/plugin/sdk"
)

func main() {
	frame := os.Getenv("USD_DEBUG_FRAME")
	if frame == "" {
		frame = "{}"
	}
	// 帧后面接一个永不写入的管道：请求处理完进程不退出，
	// 调试现场留给设计器，停止调试时由设计器收掉进程。
	pr, pw, _ := os.Pipe()
	_ = pw
	in := io.MultiReader(strings.NewReader(frame+"\n"), pr)
	code := sdk.ServeIO(in, os.Stdout, (&impl{}).Handle, %q)
	os.Exit(code)
}
`, mode)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainSrc), 0o644); err != nil {
		return err
	}

	exe := filepath.Join(dir, o.Manifest.Entry)
	args := []string{"build", "-gcflags", "all=-N -l", "-o", exe, "."}
	cmd := exec.Command(goBin(o.GoBin), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("调试构建失败: %v\n%s", err, strings.TrimSpace(string(out)))
	}
	s.set(func() {
		s.exe = exe
		s.entry = o.Manifest.Entry
	})
	return nil
}

func goBin(v string) string {
	if v != "" {
		return v
	}
	return "go"
}

func sanitize(s string) string {
	repl := strings.NewReplacer("|", "-", "\\", "-", "/", "-", ":", "-", " ", "-", ".", "-")
	return repl.Replace(s)
}

// copyUnit 复制源码，跳过构建产物与设计器缓存。
func copyUnit(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		name := info.Name()
		if info.IsDir() {
			if name == ".git" || name == ".designer" || name == "node_modules" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if strings.HasSuffix(strings.ToLower(name), ".exe") || strings.HasSuffix(name, ".zip") {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		target := filepath.Join(dst, rel)
		outf, err := os.Create(target)
		if err != nil {
			return err
		}
		if _, err := io.Copy(outf, in); err != nil {
			outf.Close()
			return err
		}
		return outf.Close()
	})
}

// launch 拉起 dlv dap，握手后设断点、放开程序。
func (s *session) launch(o StartOptions) error {
	s.setPhase("找空闲端口")
	port, err := freePort()
	if err != nil {
		return err
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	s.setPhase("启动调试器")
	cmd := exec.Command(o.DLV, "dap", "--listen", addr, "--check-go-version=false")
	cmd.Dir = s.dir
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动调试器失败: %w", err)
	}
	s.set(func() {
		s.endpoint = addr
		s.pid = cmd.Process.Pid
	})
	s.logDbg(fmt.Sprintf("调试器已启动：%s（PID %d）", addr, cmd.Process.Pid))
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				for _, ln := range strings.Split(strings.TrimRight(string(buf[:n]), "\n"), "\n") {
					// dlv 一启动会打版本横幅与帮助提示，那不是调试输出。
					if strings.Contains(ln, "Type 'dlv help'") || strings.Contains(ln, "Delve Debugger") {
						continue
					}
					s.logDbg("[dlv] " + ln)
				}
			}
			if err != nil {
				return
			}
		}
	}()

	var conn net.Conn
	s.setPhase("等调试器端口")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			conn = c
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	if conn == nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("调试器端口没起来（%s）", addr)
	}
	s.cmd = cmd
	s.cli = newDAPClient(conn)
	s.cli.onEvent = s.handleEvent
	s.debugg = "dlv dap · " + o.DLV

	s.setPhase("握手")
	if _, err := s.cli.request("initialize", map[string]any{
		"clientID": "unionstudiodesigner", "adapterID": "go", "pathFormat": "path",
		"linesStartAt1": true, "columnsStartAt1": true, "supportsVariableType": true,
		"locale": "zh-CN",
	}, 15*time.Second); err != nil {
		return err
	}

	s.setPhase("设断点")
	// 先预置一遍：dlv 一收到 launch 就跑程序，晚设的断点赶不上启动段。
	s.preLaunchBreakpoints(o.Breakpoints)

	env := debugEnv(o)
	_ = s.cli.send("launch", map[string]any{
		"mode": "exec", "program": s.exe, "cwd": s.dir, "args": []string{},
		"env": env, "stopOnEntry": false, "outputMode": "remote",
	})

	select {
	case <-s.initCh:
	case <-time.After(15 * time.Second):
		return fmt.Errorf("调试器没有就绪（没收到 initialized）")
	}
	s.setPhase("设断点")
	s.setBreakpoints(o.Breakpoints)
	if _, err := s.cli.request("configurationDone", map[string]any{}, 10*time.Second); err != nil {
		// 程序可能已经跑起来了（dlv 有些版本在 launch 时就放开目标）。
		// 这时候还把它当「调试没起来」就错了：记一行，交给后续事件定状态。
		s.logDbg("放开程序时调试器回了：" + err.Error())
	}
	s.setPhase("")
	s.logDbg("调试会话就绪：程序已放开")
	// 停在首行断点时 stopped 事件可能先到，别把「已暂停」改成「运行中」。
	s.set(func() {
		if s.status == "starting" {
			s.status = "running"
		}
	})
	return nil
}

// debugEnv 把插件需要的握手、端口与注入请求都塞进环境变量。
func debugEnv(o StartOptions) map[string]any {
	env := map[string]any{
		plugin.EnvMagicCookie: plugin.MagicCookie,
		plugin.EnvTransport:   plugin.TransportStdio,
		plugin.EnvInstanceID:  "designer-debug",
	}
	req := map[string]any{"v": 1, "op": defaultOp(o.Op), "args": json.RawMessage("{}")}
	if strings.TrimSpace(o.Args) != "" {
		var raw json.RawMessage
		if json.Unmarshal([]byte(o.Args), &raw) == nil {
			req["args"] = raw
		}
	}
	frame, _ := json.Marshal(req)
	env["USD_DEBUG_FRAME"] = string(frame)
	if o.Manifest != nil && o.Manifest.Service != nil {
		for _, p := range o.Manifest.Service.Ports {
			if p.Name == "" {
				continue
			}
			if n, err := freePort(); err == nil {
				env[plugin.PortEnv(p.Name)] = fmt.Sprint(n)
			}
		}
	}
	return env
}

func defaultOp(op string) string {
	if strings.TrimSpace(op) == "" {
		return "echo"
	}
	return strings.TrimSpace(op)
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}