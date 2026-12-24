package library

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// flaky는 취소된 ctx의 쓰기를 PostgreSQL처럼 거절하고, 끊어 둘 수 있는 색인이다.
type flaky struct {
	*memory
	saw    func(document)
	broken atomic.Bool
}

func (f *flaky) put(ctx context.Context, d document) error {
	if ctx.Err() != nil || f.broken.Load() {
		return errors.New("down")
	}
	err := f.memory.put(ctx, d)
	if f.saw != nil {
		f.saw(d)
	}
	return err
}

func driveSecrets(t *testing.T, f *fakeDrive) string {
	return secretDir(t, map[string]string{"credentials.json": string(f.credentials(t)), "folder_id": "root-folder", "api_url": f.server.URL + "/drive/v3"})
}

// noise는 압축되지 않는 글자 n바이트다.
func noise(seed uint64, n int) string {
	b := make([]byte, n)
	for i := range b {
		seed = seed*6364136223846793005 + 1442695040888963407
		b[i] = 'a' + byte(seed>>40)%26
		if i%80 == 79 {
			b[i] = '\n'
		}
	}
	return string(b)
}

func TestPushInPieces(t *testing.T) {
	ctx := context.Background()
	o := newOrigin(t)
	l := newLibrary(t, newMemory(), Config{})
	for i := range 4 {
		put(t, l, fmt.Sprintf("%d.md", i), noise(uint64(i), 3<<20))
	}
	l.gitDir = o.secrets
	l.cycle(ctx)
	if n := o.pushes.Load(); n != 2 || o.files(t) != "0.md 1.md 2.md 3.md" {
		t.Fatalf("푸시 %d번, origin의 문서 %s", n, o.files(t))
	}
	// 나누어 보내도 걸린 것만 물린다.
	l.gitDir = ""
	for i := range 6 {
		text := noise(uint64(10+i), 3<<20)
		if i == 3 {
			text += synthetic
		}
		put(t, l, fmt.Sprintf("x%d.md", i), text)
	}
	l.gitDir = o.secrets
	l.cycle(ctx)
	if got := o.files(t); got != "0.md 1.md 2.md 3.md x0.md x1.md x2.md x4.md x5.md" {
		t.Fatalf("origin의 문서: %s", got)
	}
	// 폴더 목록이 큰 커밋은 본문이 작아도 끊는다.
	put(t, l, "big/"+strings.Repeat("x", 200)+".md", "글\n")
	c, edits, _ := changes(l.vault.open(), l.vault.head())
	if n, err := weigh(l.vault.open(), c.TreeHash, edits); err != nil || n < 200 {
		t.Fatalf("폴더 목록을 세지 않는다: %d %v", n, err)
	}
}

func TestStoppedWhileConverting(t *testing.T) {
	for _, had := range []bool{false, true} {
		t.Run(fmt.Sprintf("옛 판 있음=%v", had), func(t *testing.T) {
			f, ix := newFakeDrive(t), &flaky{memory: newMemory()}
			cfg := Config{Data: t.TempDir(), DriveDir: driveSecrets(t, f)}
			l := newLibrary(t, ix, cfg)
			if had {
				f.set("id", fakeFile{name: "a.txt", body: []byte("하나")})
				l.cycle(context.Background())
			}
			f.set("id", fakeFile{name: "a.txt", body: []byte("둘")})
			ctx, stop := context.WithCancel(context.Background())
			ix.saw = func(d document) {
				if strings.HasPrefix(d.Detail, "변환을 시작했으나") {
					stop()
				}
			}
			l.cycle(ctx)
			ix.saw = nil
			if d := ix.doc(t, sourceDrive, "a.txt"); !d.Retry {
				t.Errorf("다시 하기로 적지 않았다: %+v", d)
			}
			if had && missing(l, "drive/a.txt.md") {
				t.Error("옛 Markdown을 지웠다")
			}
			l = newLibrary(t, ix, cfg)
			l.cycle(context.Background())
			if got := body(t, l, "drive/a.txt.md"); !strings.HasSuffix(got, "둘\n") {
				t.Errorf("다시 변환하지 않았다:\n%s", got)
			}
		})
	}
	// 강제로 죽은 것은 원본이 그대로면 다시 하지 않는다.
	ctx, f, ix := context.Background(), newFakeDrive(t), newMemory()
	l := newLibrary(t, ix, Config{DriveDir: driveSecrets(t, f)})
	f.set("id", fakeFile{name: "a.txt", body: []byte("하나")})
	l.cycle(ctx)
	d := ix.doc(t, sourceDrive, "a.txt")
	d.Detail = "변환을 시작했으나 끝내지 못했다"
	ix.put(ctx, d)
	ix.forget(ctx, sourceDrive)
	l.cycle(ctx)
	if got := ix.doc(t, sourceDrive, "a.txt"); got.Detail != d.Detail {
		t.Errorf("죽은 변환을 다시 했다: %+v", got)
	}
}

func TestSameNameSameIDPrefix(t *testing.T) {
	f := newFakeDrive(t)
	l := newLibrary(t, newMemory(), Config{DriveDir: driveSecrets(t, f)})
	f.set("0Babcdefghij1", fakeFile{name: "a.txt", body: []byte("첫째")})
	f.set("0Babcdefghij2", fakeFile{name: "a.txt", body: []byte("둘째")})
	// ID를 붙인 이름과 같은 이름을 사람이 지은 것까지 겹친다.
	f.set("third", fakeFile{name: "a.txt [0Babcdefghij1].md", body: []byte("셋째")})
	f.set("z", fakeFile{name: "z.txt", body: []byte("상관없는 것")})
	l.cycle(context.Background())
	for p, want := range map[string]string{"drive/a.txt [0Babcdefghij1] [third].md": "셋째", "drive/a.txt [0Babcdefghij1].md": "첫째",
		"drive/a.txt [0Babcdefghij2].md": "둘째", "drive/z.txt.md": "상관없는 것"} {
		if missing(l, p) || !strings.HasSuffix(body(t, l, p), want+"\n") {
			t.Errorf("%s에 %s가 없다", p, want)
		}
	}
}

func TestRejectionSurvivesIndexFailure(t *testing.T) {
	ctx := context.Background()
	o, ix := newOrigin(t), &flaky{memory: newMemory()}
	l := newLibrary(t, ix, Config{GitDir: o.secrets})
	o.off.Store(true)
	l.cycle(ctx)
	put(t, l, "bad.md", synthetic)
	o.off.Store(false)
	ix.broken.Store(true)
	l.cycle(ctx)
	if missing(l, "bad.md") {
		t.Error("색인에 적지 못했는데 물렸다")
	}
	ix.broken.Store(false)
	l.cycle(ctx)
	text, err := l.Report(ctx)
	if err != nil || !missing(l, "bad.md") || !strings.Contains(text, "git/bad.md: 보관하지 않았다") {
		t.Errorf("거절이 보고에 없다: %v\n%s", err, text)
	}
}

func TestSilentOrigin(t *testing.T) {
	was := patience
	patience = 300 * time.Millisecond
	t.Cleanup(func() { patience = was })
	o := newOrigin(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// 접속만 받고 아무 말도 하지 않는다.
	go func() {
		var held []net.Conn
		for {
			c, err := ln.Accept()
			if err != nil {
				for _, c := range held {
					c.Close()
				}
				return
			}
			held = append(held, c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	secrets := secretDir(t, map[string]string{"url": "ssh://git@" + ln.Addr().String() + "/docs.git",
		"ssh-privatekey": secretValue(o.secrets, "ssh-privatekey"), "known_hosts": secretValue(o.secrets, "known_hosts")})
	start := time.Now()
	l := newLibrary(t, newMemory(), Config{GitDir: secrets})
	if r := put(t, l, "a.md", "가\n"); r.Pushed || !r.Changed {
		t.Errorf("결과 %+v", r)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("여는 데와 내는 데 %v 걸렸다", took)
	}
	if st := gitState(t, l); st.Status != statusError || !strings.Contains(st.Detail, "시간 안에") {
		t.Errorf("상태 %+v", st)
	}
}

// push가 origin에서 머무는 동안에도 내고 읽을 수 있고, 그사이 붙은 문서는 거절과 되돌림을 지나도 남는다.
func TestPutDuringPush(t *testing.T) {
	eachIndex(t, func(t *testing.T, ix index) {
		ctx := context.Background()
		o := newOrigin(t)
		l := newLibrary(t, ix, Config{GitDir: o.secrets})
		o.off.Store(true)
		l.cycle(ctx)
		put(t, l, "bad.md", synthetic)
		put(t, l, "good.md", "가\n")
		o.off.Store(false)
		inside, open := make(chan struct{}), make(chan struct{})
		var once sync.Once
		gate := func() { once.Do(func() { close(inside); <-open }) }
		o.gate.Store(&gate)
		done := make(chan struct{})
		go func() { defer close(done); l.cycle(ctx) }()
		<-inside
		// 끊긴 것으로 적혀 있지 않으므로 이 Put은 차례를 기다린다. 커밋은 바로 된다.
		type answer struct {
			PutResult
			err error
		}
		answers := make(chan answer, 2)
		for _, p := range [][2]string{{"late.md", "나\n"}, {"late-bad.md", synthetic + " 둘"}} {
			go func() {
				r, err := l.Put(ctx, "s", p[0], p[1])
				answers <- answer{r, err}
			}()
		}
		until := time.Now().Add(10 * time.Second)
		for missing(l, "late.md") || missing(l, "late-bad.md") {
			if time.Now().After(until) {
				t.Error("push하는 동안 커밋하지 못한다")
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		close(open)
		<-done
		pushed, rejected := 0, 0
		for range 2 {
			a := <-answers
			if a.err == nil && a.Path == "late.md" && a.Pushed {
				pushed++
			}
			if refusal(a.err) == CodeRejected {
				rejected++
			}
		}
		if pushed != 1 || rejected != 1 || o.files(t) != "good.md late.md" {
			t.Errorf("올라감 %d, 거절 %d, origin %s", pushed, rejected, o.files(t))
		}
		if len(l.claims) != 0 {
			t.Error("끝난 Put이 남아 있다")
		}
	})
}

func TestReplaySkipsOccupied(t *testing.T) {
	ctx := context.Background()
	o := newOrigin(t)
	put(t, newLibrary(t, newMemory(), Config{GitDir: o.secrets}), "a.md/b.md", "가\n")
	o.off.Store(true)
	l := newLibrary(t, newMemory(), Config{GitDir: o.secrets})
	put(t, l, "a.md", "겹친다\n")
	put(t, l, "c.md", "나\n")
	o.off.Store(false)
	l.cycle(ctx)
	if r := put(t, l, "later.md", "다\n"); !r.Pushed || o.files(t) != "a.md/b.md c.md later.md" {
		t.Errorf("뒤의 문서가 막혔다: %+v %s", r, o.files(t))
	}
	if text, err := l.Report(ctx); err != nil || !strings.Contains(text, "git/a.md: 보관하지 않았다: 그 자리에") {
		t.Errorf("보고에 까닭이 없다: %v\n%s", err, text)
	}
}

func TestLongDrivePaths(t *testing.T) {
	long, deep := strings.Repeat("가", 400), strings.Repeat("나나나나나/", 100)
	files := []driveFile{{ID: "one", rel: long + "1.docx"}, {ID: "two", rel: long + "2.docx"}, {ID: "three", rel: long + ".pdf"},
		{ID: "four", rel: deep + "a.xlsx"}, {ID: "five", rel: strings.Repeat("x", 505) + "/.github/a.txt"}, {ID: "six", rel: long + "." + long}, {ID: "s", rel: "짧은.txt"}}
	paths := drivePaths(files)
	seen := map[string]bool{}
	for _, f := range files {
		p := paths[f.ID]
		if len(p) > maxPath || !utf8.ValidString(p) || !safePath(p) || gitReserved(p) || seen[p] {
			t.Errorf("%s: %d바이트 %q", f.ID, len(p), p)
		}
		seen[p] = true
	}
	for id, tail := range map[string]string{"one": ".docx [one].md", "two": ".docx [two].md", "three": ".pdf.md", "four": "/a.xlsx.md", "five": "/a.txt.md", "s": "drive/짧은.txt.md"} {
		if !strings.HasSuffix(paths[id], tail) {
			t.Errorf("%s: %q로 끝나지 않는다: %q", id, tail, paths[id])
		}
	}
}

func TestSearchTimeOnLongLines(t *testing.T) {
	l := newLibrary(t, newMemory(), Config{})
	put(t, l, "a.md", strings.Repeat(strings.Repeat("a", 4000)+"\n", 250))
	start := time.Now()
	_, truncated, err := l.search(context.Background(), Query{Pattern: "((a?){900}){1}b"}, 1<<20, start.Add(200*time.Millisecond))
	if took := time.Since(start); err != nil || !truncated || took > 4*time.Second {
		t.Errorf("%v %v %v", took, truncated, err)
	}
}

func TestRejectedTextIsSwept(t *testing.T) {
	ctx := context.Background()
	o, data := newOrigin(t), t.TempDir()
	cfg := Config{Data: data, GitDir: o.secrets}
	ix := newMemory()
	l := newLibrary(t, ix, cfg)
	clean := func(when string) {
		t.Helper()
		if strings.Contains(run(t, l.vault.dir, "cat-file", "--batch-all-objects", "--batch"), synthetic) {
			t.Errorf("%s: 거절된 원문이 저장소에 남았다", when)
		}
		run(t, l.vault.dir, "fsck", "--strict")
	}
	if _, err := l.Put(ctx, "s", "first.md", synthetic); refusal(err) != CodeRejected {
		t.Fatal(err)
	}
	clean("첫 문서")
	put(t, l, "a.md", "가\n")
	o.off.Store(true)
	l.cycle(ctx)
	put(t, l, "b.md", "나\n")
	put(t, l, "bad/bad.md", synthetic)
	put(t, l, "c.md", "다\n")
	// 정리하기 전에는 원문이 있어야 이 시험이 뜻이 있다.
	if !strings.Contains(run(t, l.vault.dir, "cat-file", "--batch-all-objects", "--batch"), synthetic) {
		t.Fatal("원문이 처음부터 없다")
	}
	o.off.Store(false)
	l.cycle(ctx)
	clean("밀린 것 가운데")
	if o.files(t) != "a.md b.md c.md" || !strings.HasSuffix(body(t, l, "c.md"), "다\n") {
		t.Errorf("거절되지 않은 문서: %s", o.files(t))
	}

	// 정리하다 죽어 남은 것은 다시 뜰 때와, 정리에 실패한 뒤의 다음 확인 때 치운다.
	litter := func() {
		t.Helper()
		if _, err := writeBlob(l.vault.open(), []byte(synthetic)); err != nil {
			t.Fatal(err)
		}
	}
	litter()
	l = newLibrary(t, ix, cfg)
	clean("다시 뜬 뒤")
	litter()
	l.litter = true
	l.cycle(ctx)
	clean("다음 확인 뒤")
	if l.litter {
		t.Error("다 치웠는데 표시가 남았다")
	}
}

// 물리고 치우는 동안에도 읽기와 찾기가 실패하지 않고, 함께 낸 문서가 사라지지 않는다.
func TestSweepWithReadersAndWriters(t *testing.T) {
	ctx := context.Background()
	o := newOrigin(t)
	l := newLibrary(t, newMemory(), Config{GitDir: o.secrets})
	put(t, l, "a.md", "가\n")
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	for range 3 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := l.Read(ctx, "a.md", "", 0); err != nil {
					t.Error(err)
				}
				if _, _, err := l.Search(ctx, Query{Pattern: "가"}, 1<<20); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	for i := range 16 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			p, text, want := fmt.Sprintf("n/%02d.md", i), fmt.Sprintf("문서 %d", i), "<nil>"
			if i%4 == 0 {
				text, want = text+synthetic, CodeRejected
			}
			if _, err := l.Put(ctx, "s", p, text); refusal(err) != want {
				t.Errorf("%s: %v", p, err)
			}
		}()
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	l.cycle(ctx)
	if n := strings.Count(o.files(t), "n/"); n != 12 {
		t.Errorf("origin에 %d건", n)
	}
	if _, err := openVault(l.vault.dir, time.Now()); err != nil {
		t.Error(err)
	}
	if aside, _ := filepath.Glob(l.vault.dir + ".broken-*"); len(aside) != 0 {
		t.Error("저장소가 깨졌다")
	}
}
