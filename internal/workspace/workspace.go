// Package workspace 定义 Designer 的两层容器：工作区（workspace）与单元（unit）。
//
// 工作区是一个普通目录，靠根下的 designer.workspace.json 自我描述：它不依赖
// Designer 的安装位置，整个目录搬走仍然可以打开。单元是工作区里的一个子目录，
// 带类型（当前是 us-plugin / us-page）。之所以分成两层，是因为"开发 US 插件"
// 只是第一种单元类型：以后加页面包、模块、技能，都只是新增一个类型，工作区
// 与文件、构建、联调这些能力不需要重写。
package workspace

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Schema 是工作区元文件的版本。字段只增不改语义，读到更高版本直接拒绝。
const (
	Schema   = 1
	MetaFile = "designer.workspace.json"

	// UnitUSPlugin 是 US 插件单元：有 plugin.json，可能有 Go 进程。
	UnitUSPlugin = "us-plugin"
	// UnitUSPage 是纯页面单元：只有 plugin.json 与 page.html，不起进程。
	UnitUSPage = "us-page"
)

// Unit 是工作区里的一个可开发对象。
type Unit struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Dir       string `json:"dir"` // 相对工作区根，斜杠分隔
	Label     string `json:"label"`
	CreatedAt string `json:"created_at"`
}

// Workspace 是一个已打开的工作区。root 不入元文件：它是打开时的绝对路径。
type Workspace struct {
	Schema    int    `json:"schema"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
	Units     []Unit `json:"units,omitempty"`

	root string
}

// Root 返回工作区根的绝对路径。
func (w *Workspace) Root() string { return w.root }

// MetaPath 返回元文件路径。
func (w *Workspace) MetaPath() string { return filepath.Join(w.root, MetaFile) }

// Save 把元文件原子写回。
func (w *Workspace) Save() error {
	raw, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return WriteFileAtomic(w.MetaPath(), raw)
}

// Unit 按 id 找一个单元。
func (w *Workspace) Unit(id string) (*Unit, bool) {
	for i := range w.Units {
		if w.Units[i].ID == id {
			return &w.Units[i], true
		}
	}
	return nil, false
}

// UnitDir 返回单元的绝对目录。Dir 为 "." 表示插件文件就在工程根下——
// 页面上的「工程」就是这个目录本身，不再套一层 units。
func (w *Workspace) UnitDir(u *Unit) (string, error) {
	d := strings.TrimSpace(filepath.ToSlash(u.Dir))
	if d == "" || d == "." {
		return w.root, nil
	}
	return SafeJoin(w.root, d)
}

// AddUnit 登记一个单元。目录必须已经在工作区里，且相对路径不能越界。
func (w *Workspace) AddUnit(u Unit) error {
	if strings.TrimSpace(u.ID) == "" {
		return fmt.Errorf("插件 id 不能为空")
	}
	if _, exists := w.Unit(u.ID); exists {
		return fmt.Errorf("插件 %s 已存在", u.ID)
	}
	dir, err := w.UnitDir(&u)
	if err != nil {
		return err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("插件目录不存在: %s", dir)
	}
	if u.CreatedAt == "" {
		u.CreatedAt = Now()
	}
	w.Units = append(w.Units, u)
	sort.SliceStable(w.Units, func(i, j int) bool { return w.Units[i].ID < w.Units[j].ID })
	return w.Save()
}

// RemoveUnit 只摘登记，不删目录：删文件是显式动作，由调用方单独做。
func (w *Workspace) RemoveUnit(id string) error {
	out := w.Units[:0]
	found := false
	for _, u := range w.Units {
		if u.ID == id {
			found = true
			continue
		}
		out = append(out, u)
	}
	if !found {
		return fmt.Errorf("插件 %s 不存在", id)
	}
	w.Units = out
	return w.Save()
}

// Load 打开一个已存在的工作区目录。
func Load(dir string) (*Workspace, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(abs, MetaFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%s 不是工程目录（缺少 %s）：请用「新建工程」创建", abs, MetaFile)
		}
		return nil, err
	}
	w := &Workspace{}
	if err := json.Unmarshal(raw, w); err != nil {
		return nil, fmt.Errorf("工程元文件不是合法 JSON: %w", err)
	}
	if w.Schema > Schema {
		return nil, fmt.Errorf("工程元文件版本 %d 高于本程序支持的 %d", w.Schema, Schema)
	}
	if w.Schema == 0 {
		w.Schema = Schema
	}
	if strings.TrimSpace(w.Name) == "" {
		w.Name = filepath.Base(abs)
	}
	w.root = abs
	// 单元目录丢了不算错误：目录被人手工删掉时，工作区仍然要能打开。
	return w, nil
}

// Adopt 把一个「已经是插件工程」的目录登记成工作区：根下已经有 plugin.json，
// 插件文件就在根目录，元文件只补 Unit(dir=".")，不挪动任何文件。
func Adopt(dir string) (*Workspace, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(abs, "plugin.json"))
	if err != nil {
		return nil, fmt.Errorf("%s 里没有 plugin.json，不是插件工程", abs)
	}
	var probe struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Kind  string `json:"kind"`
		Entry string `json:"entry"`
	}
	_ = json.Unmarshal(raw, &probe)
	id := strings.TrimSpace(probe.ID)
	if id == "" {
		id = filepath.Base(abs)
	}
	name := strings.TrimSpace(probe.Name)
	if name == "" {
		name = id
	}
	w := &Workspace{Schema: Schema, Name: name, CreatedAt: Now(), root: abs}
	w.Units = []Unit{{ID: id, Type: UnitUSPlugin, Dir: ".", Label: name, CreatedAt: Now()}}
	if probe.Kind == "page" || (probe.Kind == "" && probe.Entry == "") {
		w.Units[0].Type = UnitUSPage
	}
	if err := w.Save(); err != nil {
		return nil, err
	}
	return w, nil
}

// Create 在 parent 下建一个新工作区，返回打开结果。
func Create(parent, name string) (*Workspace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("工程名称不能为空")
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	base := Slug(name)
	dir := filepath.Join(parent, base)
	for i := 2; ; i++ {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			break
		}
		dir = filepath.Join(parent, fmt.Sprintf("%s-%d", base, i))
		if i > 200 {
			return nil, fmt.Errorf("同名工程目录过多: %s", base)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	w := &Workspace{Schema: Schema, Name: name, CreatedAt: Now(), root: dir}
	if err := w.Save(); err != nil {
		return nil, err
	}
	return w, nil
}

// Ref 是登记表里的一条工作区记录。
// 两个时间都存 RFC3339，前端直接展示；LastOpenedAt 同时用于「最近工程」排序。
type Ref struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Path         string `json:"path"`
	Units        int    `json:"units"`
	CreatedAt    string `json:"created_at,omitempty"`
	LastOpenedAt string `json:"last_opened_at,omitempty"`
}

// Store 是工作区登记表，存在实例根的 .designer/state.json。
type Store struct {
	path string
	mu   sync.Mutex
	st   state
}

type state struct {
	Schema     int    `json:"schema"`
	Active     string `json:"active"`
	Workspaces []Ref  `json:"workspaces"`
}

// OpenStore 读取（或初始化）登记表。
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, st: state{Schema: Schema}}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s.st); err != nil {
			return nil, fmt.Errorf("工程登记表损坏: %w", err)
		}
	case os.IsNotExist(err):
		// 第一次启动：空登记表。
	default:
		return nil, err
	}
	for i := range s.st.Workspaces {
		ref := &s.st.Workspaces[i]
		if n := countUnits(ref.Path); n > 0 {
			ref.Units = n
		}
		// 老登记表只有路径：创建时间从工程元文件补，打开时间退化为创建时间。
		if ref.CreatedAt == "" {
			ref.CreatedAt = metaCreatedAt(ref.Path)
		}
		if ref.LastOpenedAt == "" {
			ref.LastOpenedAt = ref.CreatedAt
		}
	}
	return s, nil
}

// metaCreatedAt 读工作区元文件里的创建时间；读不到返回空串。
func metaCreatedAt(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, MetaFile))
	if err != nil {
		return ""
	}
	var probe struct {
		CreatedAt string `json:"created_at"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return ""
	}
	return strings.TrimSpace(probe.CreatedAt)
}

// countUnits 读工作区元文件数单元；读不到就按 0 算。
func countUnits(dir string) int {
	raw, err := os.ReadFile(filepath.Join(dir, MetaFile))
	if err != nil {
		return 0
	}
	var probe struct {
		Units []Unit `json:"units"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return 0
	}
	return len(probe.Units)
}

// List 返回登记表副本，最近打开的在最前：开始页与下拉都按这个顺序列。
func (s *Store) List() []Ref {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Ref(nil), s.st.Workspaces...)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].LastOpenedAt > out[j].LastOpenedAt
	})
	return out
}

// Active 返回当前工作区 id。
func (s *Store) Active() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Active
}

// SetActive 切换当前工作区；id 为空表示关闭当前工作区，回到开始页。
func (s *Store) SetActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		s.st.Active = ""
		return s.saveLocked()
	}
	for _, r := range s.st.Workspaces {
		if r.ID == id {
			s.st.Active = id
			s.markOpened(id)
			return s.saveLocked()
		}
	}
	return fmt.Errorf("工程 %s 未登记", id)
}

// markOpened 记下「最近打开」时间，最近工程据此排序。
func (s *Store) markOpened(id string) {
	now := Now()
	for i := range s.st.Workspaces {
		if s.st.Workspaces[i].ID == id {
			s.st.Workspaces[i].LastOpenedAt = now
			if s.st.Workspaces[i].CreatedAt == "" {
				s.st.Workspaces[i].CreatedAt = metaCreatedAt(s.st.Workspaces[i].Path)
			}
			return
		}
	}
}

// Register 登记并打开一个工作区目录；已登记时刷新名称与路径。
func (s *Store) Register(dir string) (*Workspace, error) {
	w, err := Load(dir)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := RefID(w.root)
	now := Now()
	found := false
	for i := range s.st.Workspaces {
		if s.st.Workspaces[i].ID == id || samePath(s.st.Workspaces[i].Path, w.root) {
			created := s.st.Workspaces[i].CreatedAt
			if created == "" {
				created = w.CreatedAt
			}
			s.st.Workspaces[i] = Ref{ID: id, Name: w.Name, Path: w.root, Units: len(w.Units), CreatedAt: created, LastOpenedAt: now}
			found = true
			break
		}
	}
	if !found {
		s.st.Workspaces = append(s.st.Workspaces, Ref{ID: id, Name: w.Name, Path: w.root, Units: len(w.Units), CreatedAt: w.CreatedAt, LastOpenedAt: now})
	}
	s.st.Active = id
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return w, nil
}

// Unregister 只摘登记，不删任何文件。
func (s *Store) Unregister(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.st.Workspaces[:0]
	found := false
	for _, r := range s.st.Workspaces {
		if r.ID == id {
			found = true
			continue
		}
		out = append(out, r)
	}
	if !found {
		return fmt.Errorf("工程 %s 未登记", id)
	}
	s.st.Workspaces = out
	if s.st.Active == id {
		s.st.Active = ""
		if len(out) > 0 {
			s.st.Active = out[0].ID
		}
	}
	return s.saveLocked()
}

// Touch 刷新一条记录的单元数与名称（打开、新建单元后调用），并更新时间。
func (s *Store) Touch(w *Workspace) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := RefID(w.root)
	now := Now()
	for i := range s.st.Workspaces {
		if s.st.Workspaces[i].ID == id {
			created := s.st.Workspaces[i].CreatedAt
			if created == "" {
				created = w.CreatedAt
			}
			s.st.Workspaces[i].Name = w.Name
			s.st.Workspaces[i].Units = len(w.Units)
			s.st.Workspaces[i].CreatedAt = created
			if s.st.Workspaces[i].LastOpenedAt == "" {
				s.st.Workspaces[i].LastOpenedAt = now
			}
			return s.saveLocked()
		}
	}
	s.st.Workspaces = append(s.st.Workspaces, Ref{ID: id, Name: w.Name, Path: w.root, Units: len(w.Units), CreatedAt: w.CreatedAt, LastOpenedAt: now})
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.path, append(raw, '\n'))
}

// RefID 由绝对路径派生，稳定可复现：同一目录重复登记不会出现两条。
func RefID(path string) string {
	sum := sha1.Sum([]byte(strings.ToLower(filepath.Clean(path))))
	return "ws-" + hex.EncodeToString(sum[:])[:8]
}

func samePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return strings.EqualFold(a, b)
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

// Slug 把人类可读的名字转成目录名：保留字母（含中文）与数字，其余分隔符折叠成连字符。
// 中文名在 Windows 上完全合法，没有必要为了"看起来像英文"而丢掉它。
func Slug(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			b.WriteRune(r)
			lastDash = false
		case unicode.IsSpace(r) || strings.ContainsRune(`-_./\:*?"<>|`, r):
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "workspace"
	}
	runes := []rune(out)
	if len(runes) > 40 {
		out = string(runes[:40])
	}
	return out
}

// Now 返回带时区的 ISO 时间串。
func Now() string { return time.Now().Format(time.RFC3339) }

