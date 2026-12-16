// Package preview 是常驻预览宿主：按平台同样的规则把一个插件进程拉起来，
// 替它准备好沙箱目录、环境变量和端口，应答它的宿主调用，把输出流与帧
// 留在内存里给设计器看。
//
// 它与「联调」的区别：联调发一帧就结束；预览会一直托管进程，直到用户停止
// 或设计器退出。插件的工作目录、数据目录都在一次性的沙箱里，写坏了也碰不到
// 工程目录本身。
package preview

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"unionstudio/platform/plugin"

	"unionstudiodesigner/internal/probe"
)

// Frame 是预览时间线上的一帧。
type Frame = probe.Frame

// Options 是一次预览的输入。
type Options struct {
	Key     string // ws|unit
	Exe     string // 工程里的构建产物
	UnitDir string // 工程目录（复制进沙箱的源）
	Dir     string // 沙箱根
	Kind    string
	Ports   map[string]int
	Config  map[string]string
	ID      string
	Debug   bool
}

// Snapshot 是给界面的状态快照。
type Snapshot struct {
	Running    bool           `json:"running"`
	Status     string         `json:"status"` // starting / running / stopped / failed
	Debug      bool           `json:"debug"`
	PID        int            `json:"pid"`
	Port       int            `json:"port"`
	Ports      map[string]int `json:"ports,omitempty"`
	StartedMS  int64          `json:"started_ms"`
	Exe        string         `json:"exe,omitempty"`
	Error      string         `json:"error,omitempty"`
	ExitCode   int            `json:"exit_code"`
	Heartbeats int            `json:"heartbeats"`
	Logs       []string       `json:"logs"`
	Frames     []Frame        `json:"frames"`
	Locations  []Location     `json:"locations,omitempty"`
}

// Location 是日志里能认出来的一处源码位置。
type Location struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// Session 是一个正在预览的插件进程。
type Session struct {
	mu       sync.Mutex
	key      string
	opts     Options
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	status   string
	errText  string
	exitCode int
	port     int
	hb       int
	logs     []string
	frames   []Frame
	started  time.Time
	stopped  bool
}

const (
	maxLogs   = 600
	maxFrames = 300
)

// Manager 持有所有预览会话。
type Manager struct {
	mu sync.Mutex
	m  map[string]*Session
}

// NewManager 建一个空的预览管理器。
func NewManager() *Manager { return &Manager{m: map[string]*Session{}} }

// Get 取一个会话（可能已结束）。
func (mg *Manager) Get(key string) *Session {
	mg.mu.Lock()
	defer mg.mu.Unlock()
	return mg.m[key]
}

// Stop 停掉一个会话。
func (mg *Manager) Stop(key string) {
	if s := mg.Get(key); s != nil {
		s.Stop()
	}
}

// StopAll 停掉全部会话（设计器退出时用）。
func (mg *Manager) StopAll() {
	mg.mu.Lock()
	list := make([]*Session, 0, len(mg.m))
	for _, s := range mg.m {
		list = append(list, s)
	}
	mg.mu.Unlock()
	for _, s := range list {
		s.Stop()
	}
}

// Start 拉起一次预览。同一个 key 上已有会话时先停掉它。
func (mg *Manager) Start(o Options) *Session {
	mg.Stop(o.Key)
	s := &Session{key: o.Key, opts: o, status: "starting", started: time.Now(), port: 0}
	mg.mu.Lock()
	mg.m[o.Key] = s
	mg.mu.Unlock()
	s.start()
	return s
}

func (s *Session) log(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, line)
	if len(s.logs) > maxLogs {
		s.logs = s.logs[len(s.logs)-maxLogs:]
	}
}

func (s *Session) frame(dir, kind, text, note string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, Frame{Dir: dir, Kind: kind, Text: text, Note: note, AtMS: time.Since(s.started).Milliseconds()})
	if len(s.frames) > maxFrames {
		s.frames = s.frames[len(s.frames)-maxFrames:]
	}
}

func (s *Session) setStatus(st, errText string) {
	s.mu.Lock()
	s.status = st
	if errText != "" {
		s.errText = errText
	}
	s.mu.Unlock()
}

// prepare 把工程复制进一次性的沙箱：插件在沙箱里写文件、建目录都不会污染工程。
func (s *Session) prepare() (string, error) {
	root := s.opts.Dir
	if err := os.RemoveAll(root); err != nil {
		return "", err
	}
	app := filepath.Join(root, "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		return "", err
	}
	if err := copyTree(s.opts.UnitDir, app); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(s.opts.UnitDir, s.opts.Exe)
	if err != nil || strings.HasPrefix(rel, "..") {
		rel = filepath.Base(s.opts.Exe)
	}
	dst := filepath.Join(app, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if err := copyFile(s.opts.Exe, dst); err != nil {
		return "", err
	}
	return app, nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			switch name {
			case ".git", ".designer", "bin", "node_modules", ".idea":
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if strings.HasSuffix(name, ".zip") {
			return nil
		}
		return copyFile(p, filepath.Join(dst, rel))
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (s *Session) start() {
	app, err := s.prepare()
	if err != nil {
		s.setStatus("failed", "准备沙箱失败: "+err.Error())
		return
	}
	o := s.opts
	env, err := probe.EnvFor(probe.Options{
		Dir: filepath.Join(o.Dir, "sandbox"), Kind: o.Kind, Ports: o.Ports,
		Config: o.Config, PluginID: o.ID,
	})
	if err != nil {
		s.setStatus("failed", "准备环境变量失败: "+err.Error())
		return
	}
	cmd := exec.Command(filepath.Join(app, relOf(o.UnitDir, o.Exe)))
	cmd.Dir = app
	cmd.Env = env
	hideWindow(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		s.setStatus("failed", "打开 stdin 失败: "+err.Error())
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		s.setStatus("failed", "打开 stdout 失败: "+err.Error())
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		s.setStatus("failed", "打开 stderr 失败: "+err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		s.setStatus("failed", "启动失败: "+err.Error())
		return
	}
	s.mu.Lock()
	s.cmd = cmd
	s.stdin = stdin
	s.mu.Unlock()

	go s.readStderr(stderr)
	go s.watch(cmd)

	// 第一行必须是握手帧；与平台一致，6 秒没等到就判失败。
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	var first string
	select {
	case l, ok := <-lines:
		if !ok {
			s.setStatus("failed", "进程已退出，没有收到握手帧")
			return
		}
		first = l
	case <-time.After(6 * time.Second):
		s.setStatus("failed", "6 秒内没有收到握手帧：进程可能没起来，或第一行写了日志")
		s.Stop()
		return
	}
	s.frame("out", "handshake", first, "握手帧")
	var hs plugin.Handshake
	if err := json.Unmarshal([]byte(first), &hs); err != nil {
		s.setStatus("failed", "第一行不是 JSON："+err.Error())
		s.Stop()
		return
	}
	if hs.Mode != o.Kind {
		s.setStatus("failed", fmt.Sprintf("握手申报的形态 %q 与 plugin.json 里的 %q 不一致", hs.Mode, o.Kind))
		s.Stop()
		return
	}

	go s.pump(lines, stdin)

	if o.Kind == plugin.KindService {
		// 服务型插件：Start 里监听端口，等到端口真的能连上再算跑起来。
		if ports := o.Ports; len(ports) > 0 {
			name := firstPortName(ports)
			if name != "" {
				s.port = ports[name]
			}
		}
		if s.port > 0 && !waitPort(s.port, 8*time.Second) {
			s.setStatus("failed", fmt.Sprintf("端口 %d 在 8 秒内没有监听：检查 Start 里是否真的 Listen 了", s.port))
			return
		}
		s.setStatus("running", "")
		return
	}
	// 一次性插件：进程常驻等请求，靠 stdin 关闭退出。
	s.setStatus("running", "")
}

func relOf(base, path string) string {
	if rel, err := filepath.Rel(base, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return filepath.Base(path)
}

func firstPortName(ports map[string]int) string {
	names := make([]string, 0, len(ports))
	for n := range ports {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	// 优先叫 http 的端口：它就是页面入口。
	for _, n := range names {
		if strings.EqualFold(n, "http") {
			return n
		}
	}
	return names[0]
}

func waitPort(port int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 300*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false
}

// pump 读插件 stdout：心跳、宿主调用、日志各归各的位置。
func (s *Session) pump(lines <-chan string, stdin io.WriteCloser) {
	for line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var frame map[string]json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &frame); err != nil {
			s.log(line)
			s.frame("out", "log", line, "输出")
			continue
		}
		if _, ok := frame["event"]; ok {
			s.mu.Lock()
			s.hb++
			s.mu.Unlock()
			s.frame("out", "heartbeat", trimmed, "心跳")
			continue
		}
		if h, ok := frame["host"]; ok {
			var method string
			_ = json.Unmarshal(h, &method)
			id := "h0"
			if v, ok := frame["id"]; ok {
				_ = json.Unmarshal(v, &id)
			}
			s.frame("out", "host", trimmed, "宿主调用 "+method)
			s.answerHost(stdin, id, method)
			continue
		}
		s.frame("out", "frame", trimmed, "输出帧")
	}
}

// answerHost 用最小可信的实现回宿主调用：预览不假装成功，没实现就明确拒绝。
func (s *Session) answerHost(w io.Writer, id, method string) {
	out := map[string]any{"v": plugin.HostProtocol, "id": id, "ok": true, "result": map[string]any{}}
	switch method {
	case "log.write", "notify", "progress.report":
	case "config.get":
		vals := map[string]string{}
		for k, v := range s.opts.Config {
			vals[k] = v
		}
		out["result"] = map[string]any{"values": vals}
	case "secret.get":
		out["result"] = map[string]any{"value": "preview-secret"}
	case "download.enqueue", "download.status", "download.list":
		out["result"] = map[string]any{"id": "d-preview", "state": "queued", "items": []any{}}
	case "download.cancel":
	default:
		out["ok"] = false
		out["error"] = map[string]any{"code": "UNSUPPORTED", "message": "预览宿主没有实现宿主方法 " + method}
	}
	raw, _ := json.Marshal(out)
	_, _ = w.Write(append(raw, '\n'))
	s.frame("in", "host", string(raw), "回宿主 "+method)
}

func (s *Session) readStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		s.log(line)
	}
}

func (s *Session) watch(cmd *exec.Cmd) {
	err := cmd.Wait()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	s.mu.Lock()
	s.exitCode = code
	stopped := s.stopped
	st := s.status
	s.mu.Unlock()
	if stopped {
		s.setStatus("stopped", "")
		return
	}
	if st == "failed" {
		return
	}
	if code == 0 {
		s.setStatus("stopped", "进程已退出（退出码 0）")
	} else {
		s.setStatus("failed", fmt.Sprintf("进程异常退出，退出码 %d", code))
	}
}

// Stop 先礼后兵：关 stdin 让插件自己收尾，等不到就杀。
func (s *Session) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	stdin := s.stdin
	cmd := s.cmd
	s.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd == nil || cmd.Process == nil {
		return
	}
	// 交给 watch() 里的 cmd.Wait 收尾：这里只等状态变化，超时就杀。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		code := s.exitCode
		st := s.status
		s.mu.Unlock()
		if code != 0 || st == "stopped" || st == "failed" {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	s.setStatus("stopped", "")
}

// Port 返回可反代的端口（没有就是 0）。
func (s *Session) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != "running" {
		return 0
	}
	return s.port
}

// Snapshot 取当前状态；日志与帧是拷贝，界面读的时候不会被并发改。
func (s *Session) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	logs := append([]string(nil), s.logs...)
	frames := append([]Frame(nil), s.frames...)
	ports := map[string]int{}
	for k, v := range s.opts.Ports {
		ports[k] = v
	}
	return Snapshot{
		Running:    s.status == "running",
		Status:     s.status,
		Debug:      s.opts.Debug,
		PID:        pidOf(s.cmd),
		Port:       s.port,
		Ports:      ports,
		StartedMS:  s.started.UnixMilli(),
		Exe:        s.opts.Exe,
		Error:      s.errText,
		ExitCode:   s.exitCode,
		Heartbeats: s.hb,
		Logs:       logs,
		Frames:     frames,
		Locations:  scanLocations(logs),
	}
}

func pidOf(cmd *exec.Cmd) int {
	if cmd == nil || cmd.Process == nil {
		return 0
	}
	return cmd.Process.Pid
}

// scanLocations 从日志里挑出 `xxx.go:123` 这样的位置，供界面一键跳转。
func scanLocations(lines []string) []Location {
	seen := map[string]bool{}
	out := []Location{}
	for _, line := range lines {
		for _, tok := range strings.FieldsFunc(line, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '(' || r == ')' || r == ',' || r == '['
		}) {
			idx := strings.LastIndex(tok, ".go:")
			if idx < 0 {
				continue
			}
			num := tok[idx+4:]
			cut := 0
			for cut < len(num) && num[cut] >= '0' && num[cut] <= '9' {
				cut++
			}
			if cut == 0 {
				continue
			}
			lineNo := 0
			fmt.Sscanf(num[:cut], "%d", &lineNo)
			file := strings.TrimPrefix(tok[:idx+3], "./")
			file = filepath.ToSlash(file)
			key := fmt.Sprintf("%s:%d", file, lineNo)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, Location{File: file, Line: lineNo})
		}
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

// LogTail 返回最近 n 行日志（界面首屏用）。
func (s *Session) LogTail(n int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := len(s.logs) - n
	if start < 0 {
		start = 0
	}
	return strings.Join(s.logs[start:], "\n")
}
