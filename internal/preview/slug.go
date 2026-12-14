package preview

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"
)

// Slug 把会话 key 变成能当目录名的短串：可读部分保留，冲突靠哈希尾段区分。
func Slug(s string) string {
	raw := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '-'
	}, s)
	raw = strings.Trim(raw, "-")
	if len(raw) > 48 {
		raw = raw[:48]
	}
	sum := sha1.Sum([]byte(s))
	tail := hex.EncodeToString(sum[:4])
	if raw == "" {
		return tail
	}
	return raw + "-" + tail
}
