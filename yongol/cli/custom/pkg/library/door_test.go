package library

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// testStore는 PG* 환경변수가 가리키는 시험용 PostgreSQL의 빈 색인이다. 없으면 건너뛴다.
func testStore(t *testing.T) *store {
	t.Helper()
	if os.Getenv("PGDATABASE") != "mdman_test" {
		t.Skip("PGDATABASE가 mdman_test가 아니어서 건너뛴다")
	}
	s, err := openStore(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	if _, err := s.db.Exec(context.Background(), `TRUNCATE mdman.documents, mdman.sources`); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFrontmatter(t *testing.T) {
	m := meta{Source: "drive:1", Sender: "a\"b: #", Time: "2026-12-25T00:00:00Z"}
	for _, c := range []struct{ title, text, want string }{
		{"없음", "# 글\n", "---\n---\n# 글\n"},
		{"빈 문서", "", "---\n---\n"},
		{"낸 쪽의 것", "---\ntitle: 글 # 주석\ntags: [a, b]\n---\n본문\n", "---\ntitle: 글 # 주석\ntags: [a, b]\n---\n본문\n"},
		{"가로줄로 시작", "---\n본문\n", "---\n---\n---\n본문\n"},
		{"사전이 아님", "---\n그냥 글\n---\n본문\n", "---\n---\n---\n그냥 글\n---\n본문\n"},
		{"깨진 YAML", "---\na: [\n---\n본문\n", "---\n---\n---\na: [\n---\n본문\n"},
		{"빈 블록", "---\n---\n본문\n", "---\n---\n---\n---\n본문\n"},
		{"들여쓴 사전", "---\n  time: \"x\"\n  b: 1\n---\n본문\n", "---\n---\n---\n  time: \"x\"\n  b: 1\n---\n본문\n"},
		{"낸 쪽이 쓴 mdman", "---\nmdman: 내 값\nb: 1\n---\n본문\n", "---\n---\n---\nmdman: 내 값\nb: 1\n---\n본문\n"},
		{"여러 문서", "---\na: 1\n...\nb: 2\n---\n본문\n", "---\n---\n---\na: 1\n...\nb: 2\n---\n본문\n"},
	} {
		got := compose(m, c.text)
		own := "mdman:\n  source: \"drive:1\"\n  sender: \"a\\\"b: #\"\n  time: \"2026-12-25T00:00:00Z\"\n"
		if strings.Replace(got, own, "", 1) != c.want {
			t.Errorf("%s:\n%s", c.title, got)
		}
		if back, rest := split(got); back != m || rest != c.text {
			t.Errorf("%s: 되돌리면 %+v %q", c.title, back, rest)
		}
	}
	if _, err := normalize("a\xff"); err == nil {
		t.Error("UTF-8이 아닌 것을 받았다")
	}
	for in, want := range map[string]string{"a\r\nb\rc": "a\nb\nc\n", "\uFEFFa\n\n": "a\n\n", "": ""} {
		if got, _ := normalize(in); got != want {
			t.Errorf("normalize(%q) = %q", in, got)
		}
	}
}

func TestSubmissionPolicy(t *testing.T) {
	ctx := context.Background()
	l := newLibrary(t, newMemory(), Config{})
	put(t, l, "dir/a.md", "가\n")
	// 저장소에 링크가 들어 있는 경우를 만든다.
	st := l.vault.open()
	target, err := writeBlob(st, []byte("/etc"))
	if err != nil {
		t.Fatal(err)
	}
	root, _ := treeOf(st, l.vault.head())
	tree, err := writeObject(st, &object.Tree{Entries: append(root.Entries, object.TreeEntry{Name: "link", Mode: filemode.Symlink, Hash: target},
		object.TreeEntry{Name: "link.md", Mode: filemode.Symlink, Hash: target})})
	if err != nil {
		t.Fatal(err)
	}
	head, err := writeObject(st, &object.Commit{TreeHash: tree, Message: "링크"})
	if err != nil || l.vault.setHead(head) != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "a", "a.txt", "/a.md", "../a.md", "x/../a.md", "x/../../a.md", "./a.md", "a//b.md", "a.md/", ".git/a.md", "x/.GIT/a.md", "git~1/a.md",
		".g\u200cit/a.md", "drive/a.md", "drive/x/a.md", "a\\b.md", "a\nb.md", "a\x00.md", "a\xff.md", "link/a.md", "link.md", "dir/a.md/b.md", strings.Repeat("가", 341) + ".md"} {
		if _, err := l.Put(ctx, "s", p, "글\n"); refusal(err) != CodeInvalid {
			t.Errorf("%q를 받았다: %v", p, err)
		}
	}
	if !missing(l, "link.md") {
		t.Error("링크를 읽었다")
	}
	put(t, l, "폴더.md/속.md", "글\n")
	if _, err := l.Put(ctx, "s", "폴더.md", "글\n"); refusal(err) != CodeInvalid {
		t.Errorf("폴더 자리에 받았다: %v", err)
	}
	for _, p := range []string{"새 글.md", "drive.md", "drives/a.md", ".github/a.md", "a..b.md"} {
		put(t, l, p, "글\n")
	}
	if _, err := l.Put(ctx, "", "a.md", "글"); refusal(err) != CodeInvalid {
		t.Error("낸 쪽이 없는데 받았다")
	}
	if _, err := l.Put(ctx, "s", "a.md", "\xff"); refusal(err) != CodeInvalid {
		t.Error("UTF-8이 아닌데 받았다")
	}
}

func TestSearchAndRead(t *testing.T) {
	ctx := context.Background()
	l := newLibrary(t, newMemory(), Config{})
	put(t, l, "plan.md", "# 계획\n\n통문에 연결한다\nTODO: 인증서\n")
	put(t, l, "계약/임대차.md", "보증금은 일천만 원이다\n잔금은 3.14(금)에 낸다\n")
	put(t, l, "notes/log.md", "todo: 정리\n마지막 줄")
	const top = 5 // 프런트매터의 줄 수
	for _, c := range []struct {
		title string
		q     Query
		want  string
	}{
		{"낱말", Query{Pattern: "통문"}, `[{"path":"plan.md","line":8,"text":"통문에 연결한다"}]`},
		{"정규식", Query{Pattern: `^(TODO|todo): `}, `[{"path":"notes/log.md","line":6,"text":"todo: 정리"},{"path":"plan.md","line":9,"text":"TODO: 인증서"}]`},
		{"대소문자 구분", Query{Pattern: "todo"}, `[{"path":"notes/log.md","line":6,"text":"todo: 정리"}]`},
		{"대소문자 무시", Query{Pattern: "todo", IgnoreCase: true, Files: true}, `[{"path":"notes/log.md"},{"path":"plan.md"}]`},
		{"글자 그대로", Query{Pattern: "3.14(금)", Fixed: true}, `[{"path":"계약/임대차.md","line":7,"text":"잔금은 3.14(금)에 낸다"}]`},
		{"경로로 좁히기", Query{Pattern: ".", Path: "계약/임", Files: true}, `[{"path":"계약/임대차.md"}]`},
		{"없는 낱말", Query{Pattern: "없는낱말"}, `null`},
	} {
		got, truncated, err := l.Search(ctx, c.q, 1<<20)
		text, _ := json.Marshal(got)
		if err != nil || truncated || string(text) != c.want {
			t.Errorf("%s: %s %v %v", c.title, text, truncated, err)
		}
	}
	for _, q := range []Query{{Pattern: "("}, {Pattern: strings.Repeat("a", 1025)}} {
		if _, _, err := l.Search(ctx, q, 1<<20); refusal(err) != CodeInvalid {
			t.Errorf("잘못된 정규식을 받았다: %v", err)
		}
	}
	// 찾은 경로와 줄 번호는 그대로 읽는 데 쓴다.
	found, _, _ := l.Search(ctx, Query{Pattern: "통문"}, 1<<20)
	if d, err := l.Read(ctx, found[0].Path, "8:8", 0); err != nil || d.Markdown != "통문에 연결한다\n" || found[0].Line != top+3 {
		t.Errorf("찾은 줄을 읽지 못했다: %+v %v", d, err)
	}
	for _, c := range []struct{ path, lines, want, code string }{
		{"plan.md", "8:9", "통문에 연결한다\nTODO: 인증서\n", ""},
		{"plan.md", "9:", "TODO: 인증서\n", ""},
		{"plan.md", ":1", "---\n", ""},
		{"notes/log.md", "7:99", "마지막 줄\n", ""},
		{"plan.md", "4:1", "", CodeInvalid},
		{"none.md", "", "", CodeNotFound},
		{"../plan.md", "", "", CodeNotFound},
		{"/etc/hostname", "", "", CodeNotFound},
		{"notes", "", "", CodeNotFound},
	} {
		d, err := l.Read(ctx, c.path, c.lines, 0)
		if c.code != "" && refusal(err) != c.code || c.code == "" && (err != nil || d.Markdown != c.want) {
			t.Errorf("%s %s: %q %v", c.path, c.lines, d.Markdown, err)
		}
	}
}

func TestLimits(t *testing.T) {
	ctx := context.Background()
	l := newLibrary(t, newMemory(), Config{})
	put(t, l, "a.md", strings.Repeat("\"따옴표\"<태그>\t줄\n", 200))
	encoded := func(v any) int {
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		e.Encode(v)
		return b.Len() - 1
	}
	for _, limit := range []int{1, 50, 333, 1000} {
		found, truncated, err := l.Search(ctx, Query{Pattern: "줄"}, limit)
		if err != nil || !truncated || found != nil && encoded(found) > limit+2 {
			t.Errorf("찾기 상한 %d: %d바이트 %v %v", limit, encoded(found), truncated, err)
		}
		d, err := l.Read(ctx, "a.md", "", limit)
		if err != nil || !d.Truncated || encoded(d.Markdown)-2 > limit {
			t.Errorf("읽기 상한 %d: %d바이트 %v %v", limit, encoded(d.Markdown), d.Truncated, err)
		}
		if limit > 300 && !strings.HasSuffix(d.Markdown, "\n") {
			t.Errorf("줄 가운데서 잘랐다: %q", d.Markdown)
		}
	}
	if d, _ := l.Read(ctx, "a.md", "", 1<<20); d.Truncated {
		t.Error("다 들어가는데 잘랐다고 한다")
	}
	put(t, l, "long.md", strings.Repeat("가", 100000)+"끝\n다음 줄\n")
	d, err := l.Read(ctx, "long.md", "6:", 100)
	if err != nil || !d.Truncated || d.Markdown != strings.Repeat("가", 33) {
		t.Errorf("긴 줄 자르기: %q %v", d.Markdown, err)
	}
	found, truncated, err := l.Search(ctx, Query{Pattern: "가끝$", Path: "long"}, 1<<20)
	if err != nil || !truncated || len(found) != 1 || len(found[0].Text) > maxText {
		t.Errorf("긴 줄 찾기: %d건 %v %v", len(found), truncated, err)
	}

	// 상태가 많은 정규식과 긴 줄이 만나도 시간 상한을 지킨다.
	put(t, l, "slow.md", strings.Repeat("a", 4<<20))
	start := time.Now()
	_, truncated, err = l.search(ctx, Query{Pattern: "((a?){500}){2}b", Path: "slow"}, 1<<20, start.Add(300*time.Millisecond))
	if took := time.Since(start); err != nil || !truncated || took > 3*time.Second {
		t.Errorf("시간 상한: %v %v %v", took, truncated, err)
	}
}
