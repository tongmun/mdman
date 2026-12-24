package library

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

// docsDir는 읽는 쪽에 보이는 Markdown을 두는 폴더다.
func docsDir(data string) string { return filepath.Join(data, "docs") }

// safePath는 문서 경로가 docs 폴더 밖을 가리키지 않는지 본다.
func safePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) || path.Clean(p) != p {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}

// cleanName은 드라이브의 이름 하나를 경로의 한 마디로 쓸 수 있게 고친다.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return "_"
	}
	return name
}

// writeDoc는 Markdown을 같은 폴더의 임시 파일에 쓴 뒤 이름을 바꿔, 읽는 쪽이 쓰다 만 파일을 보지 않게 한다.
func writeDoc(data, p string, body []byte) error {
	if !safePath(p) {
		return errors.New("문서 경로가 올바르지 않습니다")
	}
	full := filepath.Join(docsDir(data), filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), ".mdman-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(body)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), full)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// dropDoc는 Markdown을 지우고, 비게 된 윗폴더를 docs 폴더 바로 아래까지 지운다.
func dropDoc(data, p string) error {
	if !safePath(p) {
		return nil
	}
	root := docsDir(data)
	full := filepath.Join(root, filepath.FromSlash(p))
	if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for dir := filepath.Dir(full); dir != root && strings.HasPrefix(dir, root); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break
		}
	}
	return nil
}

func readDoc(data, p string) ([]byte, error) {
	if !safePath(p) {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(filepath.Join(docsDir(data), filepath.FromSlash(p)))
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
