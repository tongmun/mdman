package library

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

// remains는 폴더 아래에서 거절된 원문이 남은 파일을 모두 찾는다. 압축된 객체와 쓰다 만 임시 파일, 묶음까지 풀어 본다.
func remains(t *testing.T, data string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(data, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if z, err := zlib.NewReader(bytes.NewReader(raw)); err == nil {
			plain, _ := io.ReadAll(z)
			raw = append(raw, plain...)
		}
		if bytes.Contains(raw, []byte(synthetic)) {
			out = append(out, strings.TrimPrefix(p, data))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(run(t, filepath.Join(data, "repo"), "cat-file", "--batch-all-objects", "--batch"), synthetic) {
		out = append(out, "객체")
	}
	return out
}

func die() {
	syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

// dieAt은 그 이름의 파일에 내용이 쌓이면 죽는다.
func dieAt(pattern string) {
	for {
		names, _ := filepath.Glob(pattern)
		for _, name := range names {
			if st, err := os.Stat(name); err == nil && st.Size() > 64<<10 {
				die()
			}
		}
	}
}

// deadly는 정한 쓰기의 앞이나 뒤에서 자기를 강제로 죽이는 색인이다.
type deadly struct {
	index
	before, after func(document) bool
}

func (x deadly) put(ctx context.Context, d document) error {
	if x.before != nil && x.before(d) {
		die()
	}
	err := x.index.put(ctx, d)
	if x.after != nil && x.after(d) {
		die()
	}
	return err
}

// TestKilledChild는 TestKilled가 따로 띄워 죽이는 쪽이다. 혼자 돌면 하는 일이 없다.
func TestKilledChild(t *testing.T) {
	at := os.Getenv("MDMAN_TEST_KILL")
	if at == "" {
		return
	}
	ctx := context.Background()
	x := deadly{index: newMemory()}
	if os.Getenv("PGDATABASE") == "mdman_test" {
		s, err := openStore(ctx)
		if err != nil {
			t.Fatal(err)
		}
		x.index = s
	}
	bad := func(d document) bool { return d.Name == "bad.md" }
	switch at {
	case "커밋한 뒤":
		x.before = bad
	case "거절을 적은 뒤":
		x.after = func(d document) bool { return bad(d) && d.State == stateFailed }
	}
	data := os.Getenv("MDMAN_TEST_DATA")
	l := newLibrary(t, x, Config{Data: data, GitDir: os.Getenv("MDMAN_TEST_GIT"), DriveDir: os.Getenv("MDMAN_TEST_DRIVE")})
	put(t, l, "good.md", "가\n")
	text := synthetic + "\n"
	switch at {
	case "객체를 쓰는 중":
		text += noise(1, 12<<20)
		go dieAt(filepath.Join(data, "repo", "objects", "pack", "tmp_obj_*"))
	case "원본을 변환하는 중":
		go dieAt(filepath.Join(data, "tmp", "source-*"))
		l.cycle(ctx)
	case "치우는 중":
		var blobs []plumbing.Hash
		for i := range 2000 {
			h, err := writeBlob(l.vault.open(), fmt.Appendf(nil, "%s %d", synthetic, i))
			if err != nil {
				t.Fatal(err)
			}
			blobs = append(blobs, h)
		}
		first := slices.MinFunc(blobs, func(a, b plumbing.Hash) int { return bytes.Compare(a[:], b[:]) }).String()
		go func() {
			for {
				if _, err := os.Lstat(filepath.Join(data, "repo", "objects", first[:2], first[2:])); err != nil {
					die()
				}
			}
		}()
	}
	_, err := l.Put(ctx, "s", "bad.md", text)
	t.Fatalf("죽지 않았다: %v", err)
}

// 거절될 문서를 다루다 강제로 죽어도, 다시 뜨면 디스크 어디에도 원문이 남지 않고 다른 문서는 그대로다.
func TestKilled(t *testing.T) {
	for _, at := range []string{"객체를 쓰는 중", "커밋한 뒤", "푸시하는 중", "거절을 적은 뒤", "치우는 중", "원본을 변환하는 중"} {
		t.Run(at, func(t *testing.T) {
			eachIndex(t, func(t *testing.T, ix index) {
				o, data := newOrigin(t), t.TempDir()
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKilledChild$")
				child.Env = append(os.Environ(), "MDMAN_TEST_KILL="+at, "MDMAN_TEST_DATA="+data, "MDMAN_TEST_GIT="+o.secrets)
				if at == "원본을 변환하는 중" {
					fake := newFakeDrive(t)
					fake.set("id", fakeFile{name: "bad.txt", body: []byte(synthetic + noise(1, 12<<20))})
					child.Env = append(child.Env, "MDMAN_TEST_DRIVE="+driveSecrets(t, fake))
				}
				if _, real := ix.(*store); !real {
					child.Env = append(child.Env, "PGDATABASE=")
				}
				started := make(chan struct{})
				if at == "푸시하는 중" {
					gate := func() {
						if <-started; o.pushes.Load() == 2 {
							child.Process.Kill()
						}
					}
					o.gate.Store(&gate)
				}
				var out bytes.Buffer
				child.Stdout, child.Stderr = &out, &out
				if err := child.Start(); err != nil {
					t.Fatal(err)
				}
				close(started)
				err := child.Wait()
				if st, ok := child.ProcessState.Sys().(syscall.WaitStatus); !ok || !st.Signaled() || st.Signal() != syscall.SIGKILL || ctx.Err() != nil {
					t.Fatalf("SIGKILL로 죽지 않았다: %v\n%s", err, out.String())
				}
				if len(remains(t, data)) == 0 {
					t.Fatal("죽은 자리에 원문이 없어 시험이 되지 않는다")
				}
				l := newLibrary(t, ix, Config{Data: data, GitDir: o.secrets})
				if left := remains(t, data); len(left) != 0 {
					t.Errorf("다시 뜬 뒤에도 원문이 남았다: %d개, %q", len(left), left[0])
				}
				if !missing(l, "bad.md") || !strings.HasSuffix(body(t, l, "good.md"), "가\n") || o.files(t) != "good.md" {
					t.Errorf("문서가 다르다. origin: %s", o.files(t))
				}
				run(t, l.vault.dir, "fsck", "--strict")
				if aside, _ := filepath.Glob(l.vault.dir + ".broken-*"); len(aside) != 0 {
					t.Error("저장소를 깨진 것으로 보았다")
				}
				_, real := ix.(*store)
				if real && at == "치우는 중" || at == "커밋한 뒤" || at == "푸시하는 중" || at == "거절을 적은 뒤" {
					if text, err := l.Report(ctx); err != nil || strings.Count(text, "git/bad.md: 보관하지 않았다") != 1 {
						t.Errorf("거절이 보고에 없다: %v\n%s", err, text)
					}
				}
				if r := put(t, l, "next.md", "나\n"); !r.Pushed {
					t.Error("뒤의 문서가 막혔다")
				}
			})
		})
	}
}

// 커밋이 되지 못한 원문은 다음 확인 때 치운다.
func TestUncommittedTextIsSwept(t *testing.T) {
	data := t.TempDir()
	l := newLibrary(t, newMemory(), Config{Data: data})
	put(t, l, "a.md", "가\n")
	// 새 끝을 적을 자리를 폴더로 막는다.
	next := filepath.Join(l.vault.dir, "mdman-next")
	if err := os.Mkdir(next, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Put(context.Background(), "s", "b.md", synthetic); err == nil {
		t.Fatal("적지 못했는데 받았다")
	}
	if err := os.Rename(next, next+"-was"); err != nil {
		t.Fatal(err)
	}
	if len(remains(t, data)) == 0 {
		t.Fatal("원문이 처음부터 없다")
	}
	l.cycle(context.Background())
	if left := remains(t, data); len(left) != 0 || missing(l, "a.md") {
		t.Errorf("원문이 남았다: %q", left)
	}
}

// 묶음을 받다 죽어 목차만 쓰다 만 채로 남아도 저장소를 깨진 것으로 만들지 않는다.
func TestHalfReceivedPack(t *testing.T) {
	o, data := newOrigin(t), t.TempDir()
	put(t, newLibrary(t, newMemory(), Config{GitDir: o.secrets}), "a.md", "가\n")
	l := newLibrary(t, newMemory(), Config{Data: data, GitDir: o.secrets})
	packs := filepath.Join(l.vault.dir, "objects", "pack")
	lists, _ := filepath.Glob(filepath.Join(packs, "pack-*.idx"))
	if len(lists) != 1 {
		t.Fatalf("받은 묶음 %d개", len(lists))
	}
	// 목차는 쓰다 말고, 묶음은 아직 임시 이름이며, 가지는 옮기기 전이다.
	pack := strings.TrimSuffix(lists[0], ".idx") + ".pack"
	if err := os.Rename(pack, filepath.Join(packs, "tmp_pack_1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lists[0], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(lists[0], 100); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"refs/heads/main", "refs/mdman/origin", "refs/mdman/fetched"} {
		if err := os.Rename(filepath.Join(l.vault.dir, name), filepath.Join(data, filepath.Base(name))); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		l = newLibrary(t, newMemory(), Config{Data: data, GitDir: o.secrets})
		if missing(l, "a.md") {
			t.Fatal("다시 받지 못했다")
		}
	}
	if aside, _ := filepath.Glob(l.vault.dir + ".broken-*"); len(aside) != 0 {
		t.Error("저장소를 깨진 것으로 보았다")
	}
	if left, _ := filepath.Glob(filepath.Join(packs, "tmp_*")); len(left) != 0 {
		t.Errorf("임시 파일이 남았다: %q", left)
	}
	run(t, l.vault.dir, "fsck", "--strict")
}
