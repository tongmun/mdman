package library

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-git/go-git/v5/plumbing/object"
	tm "github.com/tangine/tangine/go/pkg/tangine"

	"mdman/internal/tangdown/cli/services/policy"
)

// safePath는 문서 경로가 문서 영역 밖을 가리키지 않는 상대 경로인지 본다.
func safePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}

// gitReserved는 Git이 자기 폴더로 알아보는 이름(.git과 그 변형)이 경로에 있는지 본다.
// go-git이 트리에서 꺼내기를 거절하는 기준과 같아야 하므로 빈 트리에 물어본다.
func gitReserved(p string) bool {
	_, err := new(object.Tree).FindEntry(p)
	return err != object.ErrEntryNotFound && err != object.ErrDirectoryNotFound
}

func markdownName(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

// cleanName은 드라이브의 이름 하나를 경로의 한 마디로 쓸 수 있게 고친다.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(strings.ToValidUTF8(name, "_")))
	if name == "" || name == "." || name == ".." {
		return "_"
	}
	if gitReserved(name) {
		return "_" + name
	}
	return name
}

// admitted는 낸 문서를 그 경로에 받아도 되는지 정책에 묻는다.
// link는 그 경로나 윗폴더에 링크가 있는지, taken은 폴더와 문서의 자리가 겹치는지다.
func admitted(p string, link, taken bool) bool {
	c := tm.NewContext()
	c.Set("path", facts{
		"inside":   safePath(p),
		"markdown": strings.HasSuffix(p, ".md"),
		"plain":    utf8.ValidString(p) && !strings.ContainsFunc(p, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }),
		"git":      gitReserved(p),
		"drive":    strings.HasPrefix(p, sourceDrive+"/"),
		"link":     link,
		"taken":    taken,
		"bytes":    int64(len(p)),
	})
	return holds(c, policy.CheckingNaenMunseoBateum)
}

// secretValue는 Secret을 붙인 폴더에서 값 하나를 읽는다. 없으면 빈 문자열이다.
func secretValue(dir, key string) string {
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
