package library

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	one = "one@example.org"
	two = "two@example.org"
)

func stocked(t *testing.T) (*Library, *memory) {
	t.Helper()
	ix := newMemory()
	l := newLibrary(t, ix, Config{Interval: time.Minute})
	for p, text := range map[string]string{
		"안내.md":       "---\ntitle: 숨은제목\n---\n# 안내\n\n모두가 읽는 글\n",
		"규정/휴가.md":    "# 휴가\n\n연차는 Fifteen 일이다\n",
		"규정/보수/급여.md": "# 급여\n\n비밀숫자 7777\n",
		"인사/평가.md":    "# 평가\n\n비밀숫자 8888\n",
	} {
		if _, err := l.Put(context.Background(), "agent-secret", p, text); err != nil {
			t.Fatal(err)
		}
	}
	allow(ix, one, "안내.md", "규정/휴가.md")
	allow(ix, two, "인사/평가.md")
	return l, ix
}

func allow(ix *memory, email string, paths ...string) {
	for _, p := range paths {
		ix.grants[[3]string{sourceGit, p, email}] = true
	}
}

func absent(err error) bool {
	var no *Refusal
	return errors.As(err, &no) && no.Code == CodeNotFound
}

func names(list []Entry) string {
	var out []string
	for _, e := range list {
		out = append(out, e.Name+"="+e.Path)
	}
	return strings.Join(out, ",")
}

func TestFolderShowsOnlyGranted(t *testing.T) {
	l, _ := stocked(t)
	ctx := context.Background()
	f, err := l.Folder(ctx, one, "")
	if err != nil || names(f.Folders) != "규정=규정" || names(f.Documents) != "안내=안내.md" {
		t.Fatalf("맨 위: %+v %v", f, err)
	}
	f, err = l.Folder(ctx, one, "규정")
	if err != nil || len(f.Folders) != 0 || names(f.Documents) != "휴가=규정/휴가.md" {
		t.Fatalf("허용되지 않은 하위 폴더가 보인다: %+v %v", f, err)
	}
	_, none := l.Folder(ctx, one, "없는 폴더")
	for _, at := range []string{"인사", "규정/보수", "규", "규정/", "/규정", "../규정", "규정/../인사", ".", "규정/휴가.md"} {
		if _, err := l.Folder(ctx, one, at); !absent(err) || err.Error() != none.Error() {
			t.Errorf("%q: %v", at, err)
		}
	}
	if f, err := l.Folder(ctx, "none@example.org", ""); err != nil || len(f.Folders)+len(f.Documents) != 0 {
		t.Errorf("허용이 없는 사람: %+v %v", f, err)
	}
}

func TestOpenRefusesDirectLinks(t *testing.T) {
	l, ix := stocked(t)
	ctx := context.Background()
	d, err := l.Open(ctx, one, "안내.md")
	if err != nil || d.Name != "안내" || d.Markdown != "# 안내\n\n모두가 읽는 글\n" {
		t.Fatalf("%+v %v", d, err)
	}
	_, none := l.Open(ctx, one, "없는 글.md")
	for _, at := range []string{"인사/평가.md", "규정/보수/급여.md", "../안내.md", "규정/../안내.md", "/안내.md", "./안내.md", "안내", "안내.md/", "", "규정", "안내.md\x00"} {
		if _, err := l.Open(ctx, one, at); !absent(err) || err.Error() != none.Error() {
			t.Errorf("%q: %v", at, err)
		}
	}
	for _, email := range []string{"", "ONE@example.org", "one@example.org ", "%"} {
		if _, err := l.Open(ctx, email, "안내.md"); !absent(err) {
			t.Errorf("%q에게 열렸다: %v", email, err)
		}
	}
	// 허용을 거두면 바로 닫힌다.
	delete(ix.grants, [3]string{sourceGit, "안내.md", one})
	if _, err := l.Open(ctx, one, "안내.md"); !absent(err) {
		t.Errorf("거둔 뒤에도 열린다: %v", err)
	}
}

func TestOnlyConfirmedVersion(t *testing.T) {
	l, ix := stocked(t)
	ctx := context.Background()
	d := ix.doc(t, sourceGit, "안내.md")
	// 새 판이 커밋됐어도 색인이 가리키는 확정본이 보인다.
	if _, err := l.Put(ctx, "agent", "안내.md", "# 안내\n\n새 글\n"); err != nil {
		t.Fatal(err)
	}
	fresh := ix.doc(t, sourceGit, "안내.md")
	ix.put(ctx, d)
	if p, err := l.Open(ctx, one, "안내.md"); err != nil || !strings.Contains(p.Markdown, "모두가 읽는 글") {
		t.Errorf("앞 확정본이 아니다: %+v %v", p, err)
	}
	ix.put(ctx, fresh)
	if p, err := l.Open(ctx, one, "안내.md"); err != nil || !strings.Contains(p.Markdown, "새 글") {
		t.Errorf("새 확정본이 아니다: %+v %v", p, err)
	}
	// 읽을 확정본이 없는 문서는 허용돼 있어도 없다.
	fresh.State, fresh.Path, fresh.Detail = stateFailed, "", "까닭"
	ix.put(ctx, fresh)
	if _, err := l.Open(ctx, one, "안내.md"); !absent(err) {
		t.Errorf("확정본이 없는데 열린다: %v", err)
	}
	if f, _ := l.Folder(ctx, one, ""); len(f.Documents) != 0 {
		t.Errorf("확정본이 없는데 보인다: %+v", f)
	}
}

func TestFindSearchesOnlyGranted(t *testing.T) {
	l, _ := stocked(t)
	ctx := context.Background()
	for _, c := range []struct{ email, text, want string }{
		{one, "fifteen", "규정/휴가.md:연차는 Fifteen 일이다"},
		{one, "안내", "안내.md:# 안내"},
		{one, "규정", "규정/휴가.md:"},
		{one, "비밀숫자", ""},
		{one, "평가", ""},
		{two, "비밀숫자", "인사/평가.md:비밀숫자 8888"},
		// 프런트매터의 낸 쪽과 제목은 찾아지지 않는다.
		{one, "agent-secret", ""},
		{one, "숨은제목", ""},
		// 정규식이 아니다.
		{one, ".*", ""},
		{one, "  ", ""},
	} {
		hits, truncated, err := l.Find(ctx, c.email, c.text)
		var got []string
		for _, h := range hits {
			got = append(got, h.Path+":"+h.Text)
		}
		if err != nil || truncated || strings.Join(got, ",") != c.want {
			t.Errorf("%s %q: %v %v %v", c.email, c.text, got, truncated, err)
		}
	}
	if hits, truncated, err := l.find(ctx, one, "안내", time.Now().Add(-time.Second)); len(hits) != 0 || !truncated || err != nil {
		t.Errorf("시간이 지났는데 계속 찾는다: %v %v %v", hits, truncated, err)
	}
}

func TestSnippet(t *testing.T) {
	long := "앞줄\n" + strings.Repeat("가", 500) + "찾을 말" + strings.Repeat("나", 500) + "\n뒷줄"
	got := snippet(long, strings.Index(long, "찾을"))
	if n := len([]rune(got)); !strings.Contains(got, "찾을 말") || n > lead+maxSnippet+2 || strings.Contains(got, "줄") || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "…") {
		t.Errorf("%d %q", n, got)
	}
}
