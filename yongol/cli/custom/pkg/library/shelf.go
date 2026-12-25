package library

import (
	"context"
	"errors"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-git/go-git/v5/plumbing"
)

// 이 파일은 한 사람이 읽을 수 있는 문서만 다룬다. 허용은 mdman.grants에 적힌 (source, origin, 전자우편)뿐이고 없으면 거절이다.
// 경로로 Git을 바로 읽지 않는다. 허용을 확인한 색인의 줄에 적힌 판(revision)만 읽으므로, 같은 경로에 있는 다른 판이나
// 변환하는 중인 것은 보이지 않는다.

// Entry는 폴더나 문서 하나다.
type Entry struct{ Name, Path string }

// Folder는 폴더 하나의 바로 아래에서 읽을 수 있는 것이다.
type Folder struct {
	Path               string
	Folders, Documents []Entry
}

// Page는 읽을 수 있는 문서의 확정본이다. Markdown에는 프런트매터가 없다.
type Page struct {
	Entry
	UpdatedAt time.Time
	Markdown  string
}

// Hit는 찾은 문서다. Text는 처음 맞은 줄이고, 이름만 맞았으면 비어 있다.
type Hit struct {
	Entry
	Text string
}

const (
	maxHits    = 100
	maxSnippet = 160 // 보여 줄 줄의 글자 수
	lead       = 40  // 맞은 곳 앞에 보여 줄 글자 수
)

// errAbsent는 없는 것과 허용되지 않은 것을 가르지 않는다.
var errAbsent = &Refusal{CodeNotFound, "문서가 없거나 볼 수 없습니다"}

var errShelf = errors.New("문서를 읽지 못했습니다")

func entry(p string) Entry { return Entry{strings.TrimSuffix(path.Base(p), ".md"), p} }

// Folder는 폴더 하나를 연다. at이 비었으면 맨 위다. 허용된 문서가 없는 폴더는 없는 폴더와 같다.
func (l *Library) Folder(ctx context.Context, email, at string) (Folder, error) {
	out := Folder{Path: at}
	prefix := ""
	if at != "" {
		if !safePath(at) {
			return out, errAbsent
		}
		prefix = at + "/"
	}
	docs, err := l.store.granted(ctx, email)
	if err != nil {
		return out, errShelf
	}
	seen := map[string]bool{}
	for _, d := range docs {
		rest, ok := strings.CutPrefix(d.Path, prefix)
		if !ok {
			continue
		}
		name, _, deeper := strings.Cut(rest, "/")
		if !deeper {
			out.Documents = append(out.Documents, entry(d.Path))
		} else if !seen[name] {
			seen[name] = true
			out.Folders = append(out.Folders, Entry{name, prefix + name})
		}
	}
	if at != "" && len(out.Folders)+len(out.Documents) == 0 {
		return out, errAbsent
	}
	return out, nil
}

// Open은 허용된 문서 하나의 확정본을 읽는다.
func (l *Library) Open(ctx context.Context, email, at string) (Page, error) {
	if !safePath(at) {
		return Page{}, errAbsent
	}
	var last string
	for {
		d, ok, err := l.store.grantedPath(ctx, email, at)
		if err != nil {
			return Page{}, errShelf
		}
		if !ok {
			return Page{}, errAbsent
		}
		text, err := blobText(l.vault.open(), plumbing.NewHash(d.Revision))
		if err == nil {
			return Page{Entry: entry(d.Path), UpdatedAt: d.IndexedAt.UTC(), Markdown: prose(string(text))}, nil
		}
		// 읽는 사이에 판이 바뀌고 옛 객체가 치워졌으면 새 판을 읽는다.
		if d.Revision == last {
			return Page{}, errShelf
		}
		last = d.Revision
	}
}

// Find는 허용된 문서의 이름과 본문에서 글자를 찾는다. 대소문자를 가리지 않는다. 시간이나 건수의 상한에 걸리면 truncated가 참이다.
func (l *Library) Find(ctx context.Context, email, text string) ([]Hit, bool, error) {
	return l.find(ctx, email, text, time.Now().Add(searchTime))
}

func (l *Library) find(ctx context.Context, email, text string, until time.Time) (hits []Hit, truncated bool, err error) {
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) {
		return nil, false, nil
	}
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(text))
	if err != nil {
		return nil, false, errShelf
	}
	docs, err := l.store.granted(ctx, email)
	if err != nil {
		return nil, false, errShelf
	}
	for _, d := range docs {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if len(hits) == maxHits || time.Now().After(until) {
			return hits, true, nil
		}
		raw, err := blobText(l.vault.open(), plumbing.NewHash(d.Revision))
		if err != nil {
			// 찾는 사이에 판이 바뀌었다. 이 문서는 다 찾지 못한 것으로 알린다.
			truncated = true
			continue
		}
		hit, body := Hit{Entry: entry(d.Path)}, prose(string(raw))
		if at := re.FindStringIndex(body); at != nil {
			hit.Text = snippet(body, at[0])
		} else if !re.MatchString(d.Path) {
			continue
		}
		hits = append(hits, hit)
	}
	return hits, truncated, nil
}

// snippet은 at이 든 줄에서 맞은 곳의 둘레만 보여 준다.
func snippet(body string, at int) string {
	from := strings.LastIndexByte(body[:at], '\n') + 1
	head, tail := []rune(body[max(from, at-4*lead):at]), body[at:]
	if len(head) > lead || at-4*lead > from {
		head = append([]rune{'…'}, head[max(0, len(head)-lead):]...)
	}
	if end := strings.IndexByte(tail, '\n'); end >= 0 {
		tail = tail[:end]
	}
	rest := []rune(tail[:min(len(tail), 4*maxSnippet)])
	if len(rest) > maxSnippet {
		rest = append(rest[:maxSnippet], '…')
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(head)+string(rest), ""))
}

// prose는 본문만 남긴다. MDMan이 적은 항목에는 낸 쪽과 원본의 ID가 있고, 낸 쪽의 프런트매터도 읽을거리가 아니다.
func prose(text string) string {
	_, rest := split(text)
	if own := frontmatter(rest); own != "" {
		rest = strings.TrimPrefix(rest, "---\n"+own+"---\n")
	}
	return rest
}
