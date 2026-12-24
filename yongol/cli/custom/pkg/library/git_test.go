package library

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// 시험에서 비밀 노릇을 하는 글자. 진짜 비밀의 꼴이 아니다.
const synthetic = "SYNTHETIC-SECRET"

// originHook은 PushMan의 들어오는 문을 흉내 낸다. 새로 들어오는 커밋이 더한 줄을 보고, down 파일이 있으면 아무것도 받지 않는다.
const originHook = `#!/bin/sh
if [ -e down ]; then
  echo "PushMan: 받지 않았습니다. 기록을 남길 수 없습니다. 잠시 뒤 다시 푸시하세요." >&2
  exit 1
fi
while read old new ref; do
  if git log -p --format=%B "$new" --not --all | grep -q '^+.*` + synthetic + `'; then
    echo "PushMan: 받지 않았습니다. 비밀로 보이는 값이 있습니다." >&2
    exit 1
  fi
done
`

// fakeOrigin은 공개 키만 받는 SSH 문 뒤에 로컬 bare 저장소를 둔 것이다.
type fakeOrigin struct {
	bare, secrets string
	off           atomic.Bool // 접속을 끊는다
	pushes        atomic.Int64
	gate          atomic.Pointer[func()] // 푸시를 받기 전에 부른다
}

func newOrigin(t *testing.T) *fakeOrigin {
	t.Helper()
	o := &fakeOrigin{bare: filepath.Join(t.TempDir(), "docs.git")}
	run(t, "", "init", "-q", "--bare", "-b", "main", o.bare)
	if err := os.WriteFile(filepath.Join(o.bare, "hooks", "pre-receive"), []byte(originHook), 0o755); err != nil {
		t.Fatal(err)
	}
	signer := func() (ssh.Signer, []byte) {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		block, err := ssh.MarshalPrivateKey(key, "")
		if err != nil {
			t.Fatal(err)
		}
		s, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return s, pem.EncodeToMemory(block)
	}
	host, _ := signer()
	client, clientPEM := signer()
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if string(k.Marshal()) != string(client.PublicKey().Marshal()) {
			return nil, errors.New("모르는 키")
		}
		return nil, nil
	}}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go o.serve(c, cfg)
		}
	}()
	addr := l.Addr().String()
	o.secrets = secretDir(t, map[string]string{"url": "ssh://git@" + addr + "/docs.git", "ssh-privatekey": string(clientPEM),
		"known_hosts": knownhosts.Line([]string{addr}, host.PublicKey()) + "\n"})
	return o
}

func (o *fakeOrigin) serve(nc net.Conn, cfg *ssh.ServerConfig) {
	defer nc.Close()
	if o.off.Load() {
		return
	}
	conn, channels, requests, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	for in := range channels {
		ch, reqs, err := in.Accept()
		if err != nil {
			return
		}
		go func() {
			defer ch.Close()
			for req := range reqs {
				if req.Type != "exec" {
					req.Reply(false, nil)
					continue
				}
				var p struct{ Command string }
				ssh.Unmarshal(req.Payload, &p)
				req.Reply(true, nil)
				verb := "upload-pack"
				if strings.HasPrefix(p.Command, "git-receive-pack ") {
					verb = "receive-pack"
					o.pushes.Add(1)
					if gate := o.gate.Load(); gate != nil {
						(*gate)()
					}
				}
				cmd := exec.Command("git", verb, o.bare)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
				cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
				stdin, _ := cmd.StdinPipe()
				cmd.Start()
				go func() { io.Copy(stdin, ch); stdin.Close() }()
				var code uint32
				if cmd.Wait() != nil {
					code = 1
				}
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ S uint32 }{code}))
				return
			}
		}()
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", append([]string{"-c", "core.quotePath=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (o *fakeOrigin) files(t *testing.T) string {
	t.Helper()
	return strings.ReplaceAll(run(t, o.bare, "ls-tree", "-r", "--name-only", "main"), "\n", " ")
}

func put(t *testing.T, l *Library, path, text string) PutResult {
	t.Helper()
	r, err := l.Put(context.Background(), "claude-a", path, text)
	if err != nil {
		t.Fatalf("%s를 내지 못했다: %v", path, err)
	}
	return r
}

func refusal(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return fmt.Sprint(err)
}

func gitState(t *testing.T, l *Library) sourceState {
	t.Helper()
	st, err := l.store.source(context.Background(), sourceGit)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// eachIndex는 메모리 색인과, PGDATABASE가 mdman_test면 진짜 PostgreSQL에서 같은 시험을 돌린다.
func eachIndex(t *testing.T, f func(t *testing.T, ix index)) {
	t.Run("메모리", func(t *testing.T) { f(t, newMemory()) })
	t.Run("PostgreSQL", func(t *testing.T) { f(t, testStore(t)) })
}

func TestPutPushAndLastWins(t *testing.T) {
	eachIndex(t, func(t *testing.T, ix index) {
		o := newOrigin(t)
		l := newLibrary(t, ix, Config{GitDir: o.secrets})
		first := put(t, l, "notes/계획.md", "\uFEFF# 계획\r\n\r\n하나")
		if !first.Changed || !first.Pushed || len(first.Revision) != 40 || first.Path != "notes/계획.md" {
			t.Fatalf("첫 결과가 다르다: %+v", first)
		}
		kept := body(t, l, first.Path)
		if !strings.HasPrefix(kept, "---\nmdman:\n  sender: \"claude-a\"\n  time: \"") || !strings.HasSuffix(kept, "---\n# 계획\n\n하나\n") {
			t.Fatalf("보관한 꼴이 다르다:\n%s", kept)
		}
		if got := run(t, o.bare, "show", "main:notes/계획.md"); got+"\n" != kept {
			t.Fatalf("origin의 내용이 다르다:\n%s", got)
		}
		// 읽은 것을 그대로 내거나 줄 끝만 다르게 내면 새 판도 새 커밋도 없다.
		for _, same := range []string{kept, "# 계획\n\n하나\n"} {
			if r := put(t, l, first.Path, same); r.Changed || !r.Pushed || r.Revision != first.Revision {
				t.Fatalf("같은 내용인데 %+v", r)
			}
		}
		if n := run(t, o.bare, "rev-list", "--count", "main"); n != "1" {
			t.Fatalf("커밋이 %s개다", n)
		}
		// 나중 것이 이긴다.
		if r := put(t, l, first.Path, "# 계획\n\n둘\n"); !r.Changed || r.Revision == first.Revision {
			t.Fatalf("고친 결과가 다르다: %+v", r)
		}
		if got := body(t, l, first.Path); !strings.HasSuffix(got, "둘\n") || strings.Contains(got, "하나") {
			t.Fatalf("나중 것이 아니다:\n%s", got)
		}
		if st := gitState(t, l); st.Status != statusOK {
			t.Fatalf("Git 상태 %+v", st)
		}
		run(t, o.bare, "fsck", "--strict")
	})
}

func TestRejectedDocumentDoesNotBlock(t *testing.T) {
	eachIndex(t, func(t *testing.T, ix index) {
		ctx := context.Background()
		o := newOrigin(t)
		l := newLibrary(t, ix, Config{GitDir: o.secrets})
		put(t, l, "a.md", "앞 판\n")
		_, err := l.Put(ctx, "claude-a", "a.md", "값 "+synthetic+"\n")
		if refusal(err) != CodeRejected || !strings.Contains(err.Error(), "비밀로 보이는 값") || strings.Contains(err.Error(), synthetic) {
			t.Fatalf("거절이 아니다: %v", err)
		}
		if got := body(t, l, "a.md"); !strings.HasSuffix(got, "앞 판\n") {
			t.Fatalf("앞 판이 남지 않았다:\n%s", got)
		}
		if _, err = l.Put(ctx, "claude-a", "new.md", synthetic); refusal(err) != CodeRejected || !missing(l, "new.md") {
			t.Fatalf("새 문서의 거절이 다르다: %v", err)
		}
		if r := put(t, l, "b.md", "뒤의 문서\n"); !r.Pushed {
			t.Fatal("뒤의 문서가 막혔다")
		}

		// 끊긴 동안 쌓인 것 가운데 걸린 것만 물린다.
		o.off.Store(true)
		for i := range 9 {
			text := fmt.Sprintf("문서 %d\n", i)
			if i == 2 || i == 7 {
				text += synthetic
			}
			if r := put(t, l, fmt.Sprintf("many/%d.md", i), text); r.Pushed || !r.Changed {
				t.Fatalf("끊겼는데 %+v", r)
			}
		}
		if st := gitState(t, l); st.Status != statusError || !strings.Contains(st.Detail, "보내지 못한 커밋") || strings.Contains(st.Detail, "127.0.0.1") {
			t.Fatalf("끊긴 상태가 다르다: %+v", st)
		}
		o.off.Store(false)
		// 문서 탓이 아닌 거절이면 물리지 않는다.
		if err := os.WriteFile(filepath.Join(o.bare, "down"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		l.cycle(ctx)
		if st := gitState(t, l); !strings.Contains(st.Detail, "지금은 받지 못한다") || missing(l, "many/0.md") {
			t.Fatalf("PushMan이 잠시 못 받을 때가 다르다: %+v", st)
		}
		if err := os.Rename(filepath.Join(o.bare, "down"), filepath.Join(o.bare, "up")); err != nil {
			t.Fatal(err)
		}
		l.cycle(ctx)
		if got := o.files(t); got != "a.md b.md many/0.md many/1.md many/3.md many/4.md many/5.md many/6.md many/8.md" {
			t.Fatalf("origin의 문서가 다르다: %s", got)
		}
		text, err := l.Report(ctx)
		for _, want := range []string{"git/many/2.md", "git/many/7.md", "git/new.md", "앞 판을 보여 주는 문서 1건", "git/a.md"} {
			if err != nil || !strings.Contains(text, want) {
				t.Errorf("보고에 %s가 없다: %v\n%s", want, err, text)
			}
		}
		if strings.Contains(text, synthetic) {
			t.Error("보고에 걸린 값이 있다")
		}
		if n := o.pushes.Load(); func() bool { l.cycle(ctx); return o.pushes.Load() != n }() {
			t.Error("보낼 것이 없는데 다시 푸시했다")
		}
		if r := put(t, l, "many/2.md", "고친 문서\n"); !r.Pushed {
			t.Error("고쳐 낸 문서를 받지 않았다")
		}
	})
}

func TestLostDisk(t *testing.T) {
	eachIndex(t, func(t *testing.T, ix index) {
		ctx := context.Background()
		o := newOrigin(t)
		l := newLibrary(t, ix, Config{GitDir: o.secrets})
		put(t, l, "a.md", "가\n")
		rev := put(t, l, "b/c.md", "나\n").Revision

		// 디스크를 잃고 origin에도 닿지 못하는 동안 새로 받은 것은 origin 위에 다시 얹힌다.
		o.off.Store(true)
		l = newLibrary(t, ix, Config{GitDir: o.secrets})
		put(t, l, "b/c.md", "나\n")
		put(t, l, "d.md", "다\n")
		o.off.Store(false)
		l.cycle(ctx)
		if got := o.files(t); got != "a.md b/c.md d.md" {
			t.Fatalf("origin의 문서: %s", got)
		}
		if d, err := l.Read(ctx, "b/c.md", "", 0); err != nil || d.Revision != rev {
			t.Fatalf("내용이 같은데 판이 바뀌었다: %+v %v", d, err)
		}

		// 색인까지 잃어도 origin에서 모두 되살린다.
		for _, p := range []string{"a.md", "b/c.md", "d.md"} {
			if err := ix.remove(ctx, sourceGit, p); err != nil {
				t.Fatal(err)
			}
		}
		if err := ix.put(ctx, document{Source: sourceGit, Origin: "ghost.md", Name: "ghost.md", State: stateReady, Path: "ghost.md", Revision: "x"}); err != nil {
			t.Fatal(err)
		}
		l = newLibrary(t, ix, Config{GitDir: o.secrets})
		if !strings.HasSuffix(body(t, l, "a.md"), "가\n") {
			t.Fatal("되살린 내용이 다르다")
		}
		rows, _ := ix.bySource(ctx, sourceGit)
		if len(rows) != 3 || rows["b/c.md"].Revision != rev || rows["b/c.md"].IndexedAt.Year() < 2000 {
			t.Fatalf("색인이 Git과 다르다: %+v", rows)
		}
	})
}

func TestBrokenRepositoryIsSetAside(t *testing.T) {
	o, ix, data := newOrigin(t), newMemory(), t.TempDir()
	l := newLibrary(t, ix, Config{Data: data, GitDir: o.secrets})
	rev := put(t, l, "a.md", "가\n").Revision
	if err := os.Rename(filepath.Join(data, "repo", "objects", rev[:2], rev[2:]), filepath.Join(data, "lost")); err != nil {
		t.Fatal(err)
	}
	l = newLibrary(t, ix, Config{Data: data, GitDir: o.secrets})
	if !strings.HasSuffix(body(t, l, "a.md"), "가\n") {
		t.Fatal("origin에서 되살리지 못했다")
	}
	if aside, _ := filepath.Glob(filepath.Join(data, "repo.broken-*")); len(aside) != 1 {
		t.Fatalf("깨진 저장소를 남겨 두지 않았다: %v", aside)
	}
}

func TestOriginCredentials(t *testing.T) {
	ctx := context.Background()
	o := newOrigin(t)
	other := newOrigin(t)
	key := func(dir, name string) string { return secretValue(dir, name) }
	good := map[string]string{"url": key(o.secrets, "url"), "ssh-privatekey": key(o.secrets, "ssh-privatekey"), "known_hosts": key(o.secrets, "known_hosts")}
	for _, c := range []struct{ title, name, value, status, want string }{
		{"주소 없음", "url", "", statusNoCredentials, "자격이 없다"},
		{"호스트 키 목록 없음", "known_hosts", "", statusNoCredentials, "known_hosts"},
		{"HTTPS 주소", "url", "https://pushman.test.invalid/docs.git", statusError, "SSH 주소가 아니다"},
		{"모르는 호스트", "known_hosts", key(other.secrets, "known_hosts"), statusError, "호스트 키"},
		{"다른 호스트 키", "known_hosts", strings.Fields(good["known_hosts"])[0] + " " + strings.SplitN(key(other.secrets, "known_hosts"), " ", 2)[1], statusError, "호스트 키"},
		{"등록되지 않은 키", "ssh-privatekey", key(other.secrets, "ssh-privatekey"), statusError, "자격을 받지 않았다"},
	} {
		values := map[string]string{}
		for k, v := range good {
			values[k] = v
		}
		values[c.name] = c.value
		l := newLibrary(t, newMemory(), Config{GitDir: secretDir(t, values)})
		if r := put(t, l, "a.md", "가\n"); r.Pushed || !r.Changed {
			t.Errorf("%s: %+v", c.title, r)
		}
		l.cycle(ctx)
		if st := gitState(t, l); st.Status != c.status || !strings.Contains(st.Detail, c.want) || !strings.Contains(st.Detail, "보내지 못한 커밋 1개") {
			t.Errorf("%s: %q %q", c.title, st.Status, st.Detail)
		}
	}
	if n := o.pushes.Load(); n != 0 {
		t.Errorf("자격이 틀렸는데 푸시가 %d번 닿았다", n)
	}
}

// 한 번 이어졌던 origin이 딴 이력이 되면 양쪽 모두 건드리지 않는다.
func TestUnrelatedOrigin(t *testing.T) {
	o, other := newOrigin(t), newOrigin(t)
	put(t, newLibrary(t, newMemory(), Config{GitDir: other.secrets}), "x.md", "남의 것\n")
	l := newLibrary(t, newMemory(), Config{GitDir: o.secrets})
	put(t, l, "a.md", "가\n")
	l.gitDir = other.secrets
	l.cycle(context.Background())
	if st := gitState(t, l); st.Status != statusError || !strings.Contains(st.Detail, "이어지지 않는다") {
		t.Fatalf("상태 %+v", st)
	}
	if missing(l, "a.md") || other.files(t) != "x.md" {
		t.Fatal("이력이 다른 origin과 섞였다")
	}
}
