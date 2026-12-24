package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

// 푸시는 origin의 끝만 견주고 보낼 것을 고른다. 그래도 빠지는 것이 없고, origin의 끝이 알던 곳이 아니어도 전처럼 다룬다.
func TestPushFromShortHistory(t *testing.T) {
	ctx := context.Background()
	o := newOrigin(t)
	l := newLibrary(t, newMemory(), Config{GitDir: o.secrets})
	for _, text := range []string{"하나\n", "둘\n", "셋\n"} {
		put(t, l, "a.md", text)
		put(t, l, "dir/"+text[:3]+".md", text)
	}
	tips := strings.Fields(run(t, o.bare, "rev-list", "main"))
	// 옛 판과 같은 객체를 다시 달면 origin에 이미 있어도 끊기지 않는다.
	first := run(t, l.vault.dir, "rev-parse", tips[len(tips)-1]+":a.md")
	l.mu.Lock()
	h, err := find(l.vault.open(), l.vault.head(), "a.md")
	if err != nil || h.String() == first {
		t.Fatal(err)
	}
	err = l.commit([]edit{{"a.md", plumbing.NewHash(first)}}, "되돌림")
	l.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	l.cycle(ctx)
	if got := run(t, o.bare, "rev-parse", "main:a.md"); got != first {
		t.Errorf("되돌린 판이 아니다: %s", got)
	}
	run(t, o.bare, "fsck", "--strict", "--connectivity-only")

	// origin이 백업에서 되살아나 뒤로 갔다.
	run(t, o.bare, "update-ref", "refs/heads/main", tips[4])
	if r := put(t, l, "after.md", "넷\n"); !r.Pushed || run(t, o.bare, "rev-parse", "main") != l.vault.head().String() {
		t.Errorf("뒤로 간 origin에 이어 보내지 못했다: %+v %+v", r, gitState(t, l))
	}

	// 다른 쪽이 origin에 먼저 올렸다. 받아 와서 그 위에 얹는다.
	other := newLibrary(t, newMemory(), Config{GitDir: o.secrets})
	put(t, other, "other.md", "남의 것\n")
	if r := put(t, l, "mine.md", "내 것\n"); !r.Pushed || missing(l, "other.md") || !strings.Contains(o.files(t), "mine.md other.md") {
		t.Errorf("앞선 origin에 얹지 못했다: %+v %s", r, o.files(t))
	}
	run(t, o.bare, "fsck", "--strict")
}

// 치우기는 옛 이력을 다시 훑지 않지만, 옛 판과 같은 객체를 지우지 않는다.
func TestSweepKeepsHistory(t *testing.T) {
	o := newOrigin(t)
	l := newLibrary(t, newMemory(), Config{GitDir: o.secrets})
	for i := range 5 {
		put(t, l, "a.md", fmt.Sprintf("%d\n", i))
		if _, err := l.Put(context.Background(), "s", fmt.Sprintf("bad%d.md", i), synthetic); refusal(err) != CodeRejected {
			t.Fatal(err)
		}
	}
	known := len(l.vault.known)
	if known == 0 || l.litter {
		t.Fatal("치우지 않았다")
	}
	// 훑다 만 것은 기억하지 않는다.
	put(t, l, "b.md", "가\n")
	tip := l.vault.head().String()
	at := filepath.Join(l.vault.dir, "objects", tip[:2], tip[2:])
	tree := run(t, l.vault.dir, "rev-parse", tip+"^{tree}")
	treeAt := filepath.Join(l.vault.dir, "objects", tree[:2], tree[2:])
	if err := os.Rename(treeAt, treeAt+"x"); err != nil {
		t.Fatal(err)
	}
	if err := l.vault.sweep(); err == nil || len(l.vault.known) != known {
		t.Errorf("다 훑지 못했는데 기억했다: %v", err)
	}
	if _, err := os.Stat(at); err != nil {
		t.Error("훑지 못했는데 지웠다")
	}
	if err := os.Rename(treeAt+"x", treeAt); err != nil {
		t.Fatal(err)
	}
	if err := l.vault.sweep(); err != nil {
		t.Fatal(err)
	}
	if n := run(t, l.vault.dir, "rev-list", "--count", "main"); n != "6" {
		t.Errorf("커밋 %s개", n)
	}
	run(t, l.vault.dir, "fsck", "--strict")
	if left := remains(t, filepath.Dir(l.vault.dir)); len(left) != 0 {
		t.Errorf("원문이 남았다: %q", left)
	}
}
