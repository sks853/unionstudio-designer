package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// MaxTextBytes 是编辑器打开单个文件的上限。超过这个尺寸的文件本来也不适合
// 在浏览器里编辑，直接拒绝比让页面卡死更友好。
const MaxTextBytes = 2 << 20

// textExts 是允许读写与新建的扩展名。白名单而不是黑名单：工作区里可能
// 混进二进制产物，误打开一个 exe 只会得到一堆乱码。
var textExts = map[string]bool{
	".go": true, ".mod": true, ".sum": true, ".json": true, ".html": true,
	".css": true, ".js": true, ".md": true, ".txt": true, ".tmpl": true,
	".yml": true, ".yaml": true, ".toml": true, ".gitignore": true, ".svg": true,
	".uspp": true,
}

// SafeJoin 把工作区内的相对路径解析成绝对路径，并挡住越界。
//
// 三道检查：拒绝绝对路径与盘符、拒绝 .. 段、再按前缀确认结果确实落在根内。
// 符号链接不做额外解析：工作区是我们自己建的目录，链接逃逸的收益为零。
func SafeJoin(root, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", errors.New("路径不能为空")
	}
	if strings.ContainsRune(rel, 0) {
		return "", errors.New("路径含非法字符")
	}
	// Windows 上 "/etc/passwd" 不算绝对路径（没有盘符），但它显然不是工作区内的
	// 相对路径；统一按前导分隔符拒掉，两端行为才一致。
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) {
		return "", fmt.Errorf("只能使用工作区内的相对路径: %s", rel)
	}
	native := filepath.FromSlash(rel)
	if filepath.IsAbs(native) || filepath.VolumeName(native) != "" {
		return "", fmt.Errorf("只能使用工作区内的相对路径: %s", rel)
	}
	clean := filepath.Clean(native)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("路径越界: %s", rel)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(absRoot, clean)
	if full != absRoot && !strings.HasPrefix(full, absRoot+string(os.PathSeparator)) {
		return "", fmt.Errorf("路径越界: %s", rel)
	}
	return full, nil
}

// Rel 返回 abs 相对 root 的斜杠路径。
func Rel(root, abs string) (string, error) {
	r, err := filepath.Rel(root, abs)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(r), nil
}

// WriteFileAtomic 先写临时文件再改名：编辑器保存不该出现半截文件。
func WriteFileAtomic(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".write-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}()
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Entry 是文件树里的一项。
type Entry struct {
	Path  string `json:"path"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

// Tree 列出单元目录下的文件。跳过 .designer 这类内部目录与可执行产物：
// 它们在构建面板里出现，不属于源码树。
func Tree(root string, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 4000 {
		limit = 1200
	}
	out := make([]Entry, 0, 64)
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 单个文件读不了不影响整棵树
		}
		if path == root {
			return nil
		}
		name := d.Name()
		if !d.IsDir() && strings.EqualFold(name, legacyMeta) {
			return nil // 旧版工作区元文件已废弃，不再出现在工程文件树里
		}
		if !d.IsDir() && strings.EqualFold(name, EntryFileName) {
			return nil // 生成入口归设计器，作者不需要看到它，更不需要改它
		}
		if d.IsDir() {
			if name == ".designer" || name == ".git" || name == "node_modules" || name == "bin" {
				return filepath.SkipDir
			}
		}
		if strings.HasPrefix(name, ".") && name != ".gitignore" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := Rel(root, path)
		if err != nil {
			return nil
		}
		info, _ := d.Info()
		e := Entry{Path: rel, Dir: d.IsDir()}
		if info != nil {
			e.Size = info.Size()
			e.MTime = info.ModTime().Unix()
		}
		if !e.Dir && !editableExt(rel) && !isTextName(name) {
			// 非文本文件仍然列出：用户需要知道产物在哪，只是点开不可编辑。
		}
		out = append(out, e)
		count++
		if count >= limit {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

func editableExt(p string) bool { return textExts[strings.ToLower(filepath.Ext(p))] }

func isTextName(name string) bool {
	switch strings.ToLower(name) {
	case "go.mod", "go.sum", "makefile", "dockerfile", "license":
		return true
	}
	return false
}

// Editable 判断一个路径是否允许在编辑器里写。
func Editable(rel string) bool {
	return editableExt(rel) || isTextName(filepath.Base(rel))
}

// ReadText 读一个文本文件。二进制与超限都给出可读原因。
func ReadText(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s 是目录", filepath.Base(path))
	}
	if st.Size() > MaxTextBytes {
		return "", fmt.Errorf("文件超过 %d KB，编辑器不打开", MaxTextBytes>>10)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxTextBytes+1))
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return "", fmt.Errorf("%s 不是 UTF-8 文本", filepath.Base(path))
	}
	return string(raw), nil
}

// WriteText 写一个文本文件。
func WriteText(path, content string) error {
	if !Editable(path) {
		return fmt.Errorf("%s 不是允许编辑的文本类型", filepath.Base(path))
	}
	return WriteFileAtomic(path, []byte(content))
}
