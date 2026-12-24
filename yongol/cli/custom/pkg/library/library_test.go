package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testToken = "0123456789abcdef0123456789abcdef-test"
	// 규격에 적힌 예시 비밀번호다.
	testPassword = "test1234!"
)

func newServer(t *testing.T) (*server, *memory) {
	t.Helper()
	m := newMemory()
	s := &server{store: m, data: t.TempDir(), http: &http.Client{Timeout: time.Minute}, token: sha256.Sum256([]byte(testToken))}
	s.tmp = filepath.Join(s.data, "tmp")
	for _, dir := range []string{docsDir(s.data), s.tmp} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	return s, m
}

func secretDir(t *testing.T, values map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for k, v := range values {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func body(t *testing.T, s *server, path string) string {
	t.Helper()
	b, err := readDoc(s.data, path)
	if err != nil {
		t.Fatalf("%s를 읽지 못했다: %v", path, err)
	}
	return string(b)
}

func TestConversionPolicy(t *testing.T) {
	file := func(name, mime string) driveFile {
		return driveFile{ID: "x", Name: name, Mime: mime, MD5: "a", Modified: "m", Size: "1"}
	}
	same := document{Fingerprint: file("", "").fingerprint()}
	for _, c := range []struct {
		title string
		f     driveFile
		old   document
		known bool
		want  judgment
	}{
		{"처음 보는 PDF", file("a.PDF", "application/pdf"), document{}, false, judgment{Again: true, Extract: true}},
		{"그대로인 PDF", file("a.pdf", "application/pdf"), same, true, judgment{Extract: true}},
		{"바뀐 워드", file("a.docx", ""), document{Fingerprint: "old"}, true, judgment{Again: true, Extract: true}},
		{"다시 받기로 한 것", file("a.docx", ""), document{Fingerprint: same.Fingerprint, Retry: true}, true, judgment{Again: true, Extract: true}},
		{"그림", file("scan.png", "image/png"), document{}, false, judgment{Again: true, Pending: true}},
		{"한글", file("a.hwp", "application/x-hwp"), document{}, false, judgment{Again: true}},
		{"Markdown", file("a.md", "text/markdown"), document{}, false, judgment{Again: true, Verbatim: true}},
		{"구글 문서", file("회의록", mimeDocument), document{}, false, judgment{Again: true, Verbatim: true}},
		{"이름이 그림 같은 구글 문서", file("그림.png", mimeDocument), document{}, false, judgment{Again: true, Verbatim: true}},
		{"구글 스프레드시트", file("표", mimeSheet), document{}, false, judgment{Again: true, Extract: true}},
		{"구글 프레젠테이션", file("발표", mimeSlides), document{}, false, judgment{Again: true, Extract: true}},
		{"구글 설문", file("설문", mimeNative+"form"), document{}, false, judgment{Again: true}},
		{"확장자 없음", file("README", "application/octet-stream"), document{}, false, judgment{Again: true}},
	} {
		if got := judge(c.f, c.old, c.known); got != c.want {
			t.Errorf("%s: %+v, 기대 %+v", c.title, got, c.want)
		}
	}
	for _, c := range []struct {
		name  string
		chars int
		want  string
	}{
		{"a.pdf", 0, statePending}, {"a.pdf", 12, stateReady}, {"a.docx", 0, stateEmpty}, {"a.docx", 3, stateReady}, {"a.md", 0, stateEmpty},
	} {
		if got := outcome(file(c.name, ""), c.chars); got != c.want {
			t.Errorf("%s 글자 %d: %s, 기대 %s", c.name, c.chars, got, c.want)
		}
	}
	if n := countChars(" ![](a.png)\n ![그림](b.jpg) \n"); n != 0 {
		t.Errorf("그림 표기만 있는데 글자 수가 %d다", n)
	}
	if n := countChars("<!-- image -->\n"); n != 0 {
		t.Errorf("그림 자리 표기만 있는데 글자 수가 %d다", n)
	}
	if n := countChars("가 나\n![](a.png)"); n != 2 {
		t.Errorf("글자 수 %d, 기대 2", n)
	}
}

func TestPaths(t *testing.T) {
	for p, want := range map[string]bool{"git/a.md": true, "drive/가 나/다.pdf.md": true, "": false, "/etc/passwd": false, "git/../x": false,
		"git//a.md": false, "./a.md": false, "git/a.md/": false, "..": false} {
		if safePath(p) != want {
			t.Errorf("safePath(%q) = %v", p, !want)
		}
	}
	for name, want := range map[string]string{"a/b": "a_b", "..": "_", " ": "_", "보고서.pdf": "보고서.pdf", "a\\b\n": "a_b"} {
		if got := cleanName(name); got != want {
			t.Errorf("cleanName(%q) = %q, 기대 %q", name, got, want)
		}
	}
	got := drivePaths([]driveFile{{ID: "1234567890", rel: "a/x.pdf"}, {ID: "abcdefghij", rel: "a/x.pdf"}, {ID: "3", rel: "n.md"}, {ID: "4", rel: "n"}, {ID: "5", rel: "b.docx"}})
	for id, want := range map[string]string{"1234567890": "drive/a/x.pdf [12345678].md", "abcdefghij": "drive/a/x.pdf [abcdefgh].md",
		"3": "drive/n [3].md", "4": "drive/n [4].md", "5": "drive/b.docx.md"} {
		if got[id] != want {
			t.Errorf("drivePaths[%s] = %q, 기대 %q", id, got[id], want)
		}
	}
	for raw, want := range map[string][3]int{"": {1, 0, 1}, "10:40": {10, 40, 1}, "10:": {10, 0, 1}, ":40": {1, 40, 1}, "40:10": {0, 0, 0}, "x": {0, 0, 0}, "0:3": {0, 0, 0}, "5": {0, 0, 0}} {
		from, to, ok := span(raw)
		if ok != (want[2] == 1) || ok && (from != want[0] || to != want[1]) {
			t.Errorf("span(%q) = %d, %d, %v", raw, from, to, ok)
		}
	}
}

func TestDriveWithoutCredentials(t *testing.T) {
	ctx := context.Background()
	s, m := newServer(t)
	check := func(want string) {
		t.Helper()
		if _, err := s.syncDrive(ctx); err != nil {
			t.Fatal(err)
		}
		st, _ := m.source(ctx, sourceDrive)
		if st.Status != statusNoCredentials || !strings.Contains(st.Detail, want) {
			t.Fatalf("상태 %q %q, 기대: 자격 없음과 %q", st.Status, st.Detail, want)
		}
	}
	check("credentials.json")
	s.driveDir = secretDir(t, map[string]string{"folder_id": "root-folder"})
	check("credentials.json")
	fake := newFakeDrive(t)
	s.driveDir = secretDir(t, map[string]string{"credentials.json": string(fake.credentials(t))})
	check("folder_id")
	text, err := s.summary(ctx, time.Now())
	if err != nil || !strings.Contains(text, "구글 드라이브(원본을 변환한 것): 자격 없음") || !strings.Contains(text, "자격을 Secret으로 넣어 달라") {
		t.Fatalf("보고에 자격 없음이 없다: %v\n%s", err, text)
	}

	s.driveDir = secretDir(t, map[string]string{"credentials.json": `{"type":"authorized_user"}`, "folder_id": "root-folder"})
	if _, err := s.syncDrive(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := m.source(ctx, sourceDrive); st.Status != statusError || !strings.Contains(st.Detail, "서비스 계정 키가 아니다") {
		t.Fatalf("서비스 계정 키가 아닌데 상태가 %q %q다", st.Status, st.Detail)
	}
}

func TestDriveSync(t *testing.T) {
	ctx := context.Background()
	s, m := newServer(t)
	fake := newFakeDrive(t)
	s.driveDir = secretDir(t, map[string]string{"credentials.json": string(fake.credentials(t)), "folder_id": "root-folder", "api_url": fake.server.URL + "/drive/v3"})

	fake.set("f-contract", fakeFile{name: "계약", mime: mimeFolder})
	fake.set("d-docx", fakeFile{name: "임대차.docx", parent: "f-contract", body: docx(t, "보증금은 일천만 원이다")})
	fake.set("d-pdf", fakeFile{name: "안내.pdf", mime: "application/pdf", body: textPDF("Deposit due on Friday")})
	fake.set("d-scan", fakeFile{name: "스캔.pdf", mime: "application/pdf", body: scanPDF()})
	fake.set("d-png", fakeFile{name: "영수증.png", mime: "image/png", body: []byte("\x89PNG\r\n\x1a\n")})
	fake.set("d-hwp", fakeFile{name: "공문.hwp", body: []byte("hwp")})
	fake.set("d-md", fakeFile{name: "메모.md", body: []byte("\uFEFF# 메모\r\n\r\n할 일\r\n")})
	fake.set("d-gdoc", fakeFile{name: "회의록", mime: mimeDocument, exports: map[string][]byte{"text/markdown": []byte("# 회의록\n\n결정: 금요일 배포\n")}})
	fake.set("d-gsheet", fakeFile{name: "예산", mime: mimeSheet, exports: map[string][]byte{exportAs[mimeSheet].mime: xlsx(t, "2027", "서버 비용")}})
	fake.set("d-csv", fakeFile{name: "명단.csv", parent: "f-contract", body: []byte("이름,역할\n준우,대표\n")})
	fake.set("d-empty", fakeFile{name: "빈.txt", body: []byte("  \n")})
	fake.set("d-same1", fakeFile{name: "같은 이름.txt", body: []byte("첫째")})
	fake.set("d-same2", fakeFile{name: "같은 이름.txt", body: []byte("둘째")})

	run := func() tally {
		t.Helper()
		got, err := s.syncDrive(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if fake.problem != "" {
			t.Fatal(fake.problem)
		}
		if st, _ := m.source(ctx, sourceDrive); st.Status != statusOK {
			t.Fatalf("드라이브 상태 %q %q", st.Status, st.Detail)
		}
		return got
	}
	if got, want := run(), (tally{Converted: 8, Pending: 2, Unsupported: 1, Empty: 1}); got != want {
		t.Fatalf("첫 확인 %+v, 기대 %+v", got, want)
	}
	for path, want := range map[string]string{
		"drive/계약/임대차.docx.md":        "보증금은 일천만 원이다",
		"drive/안내.pdf.md":             "Deposit due on Friday",
		"drive/메모.md":                 "# 메모\n\n할 일\n",
		"drive/회의록.md":                "결정: 금요일 배포",
		"drive/예산.md":                 "## 2027",
		"drive/계약/명단.csv.md":          "준우",
		"drive/같은 이름.txt [d-same1].md": "첫째",
		"drive/같은 이름.txt [d-same2].md": "둘째",
	} {
		if got := body(t, s, path); !strings.Contains(got, want) {
			t.Errorf("%s에 %q가 없다:\n%s", path, want, got)
		}
	}
	if got := body(t, s, "drive/예산.md"); !strings.Contains(got, "서버 비용") {
		t.Errorf("스프레드시트의 칸 내용이 없다:\n%s", got)
	}
	for name, want := range map[string]string{"스캔.pdf": statePending, "영수증.png": statePending, "공문.hwp": stateUnsupported, "빈.txt": stateEmpty} {
		if d := m.doc(t, sourceDrive, name); d.State != want || d.Path != "" || d.Detail == "" {
			t.Errorf("%s: 상태 %q 경로 %q 사유 %q, 기대 상태 %q", name, d.State, d.Path, d.Detail, want)
		}
	}
	if d := m.doc(t, sourceDrive, "계약/임대차.docx"); d.OriginTime.IsZero() || d.IndexedAt.IsZero() || d.Source != sourceDrive {
		t.Errorf("원본 시각이나 색인 시각이 없다: %+v", d)
	}
	text, _ := s.summary(ctx, time.Now())
	for _, want := range []string{"OCR 대기 2건", "drive/스캔.pdf: PDF에 글자가 없다", "drive/영수증.png: 그림 파일이다", "지원하지 않는 형식 1건", "drive/공문.hwp", "빈 문서 1건", "Markdown 8건", "OCR 대기 문서를 어떻게 읽을지"} {
		if !strings.Contains(text, want) {
			t.Errorf("보고에 %q가 없다:\n%s", want, text)
		}
	}

	// 바뀐 것이 없으면 폴더를 다시 훑지 않는다.
	lists := fake.lists
	if got := run(); got.changed() || fake.lists != lists {
		t.Fatalf("바뀐 것이 없는데 %+v, 목록 요청 %d번", got, fake.lists-lists)
	}

	// 원본이 바뀌면 다시 변환한다. 이름만 바뀐 것은 받지 않고 옮긴다. 사라진 것은 지운다.
	fake.set("d-docx", fakeFile{name: "임대차.docx", parent: "f-contract", body: docx(t, "보증금은 이천만 원이다")})
	renamed := *fake.files["d-pdf"]
	renamed.name = "입주 안내.pdf"
	fake.mu.Lock()
	fake.files["d-pdf"] = &renamed
	fake.mu.Unlock()
	fake.drop("d-csv")
	fake.drop("d-same2")
	if got, want := run(), (tally{Converted: 1, Removed: 2}); got != want {
		t.Fatalf("바뀐 뒤 확인 %+v, 기대 %+v", got, want)
	}
	if got := body(t, s, "drive/계약/임대차.docx.md"); !strings.Contains(got, "이천만 원") || strings.Contains(got, "일천만 원") {
		t.Errorf("다시 변환한 내용이 아니다:\n%s", got)
	}
	if got := body(t, s, "drive/입주 안내.pdf.md"); !strings.Contains(got, "Deposit due on Friday") {
		t.Errorf("옮긴 문서의 내용이 다르다:\n%s", got)
	}
	// 같은 이름이 하나만 남으면 ID를 붙이지 않은 경로로 돌아온다.
	if got := body(t, s, "drive/같은 이름.txt.md"); !strings.Contains(got, "첫째") {
		t.Errorf("같은 이름이 풀린 문서의 내용이 다르다:\n%s", got)
	}
	for _, gone := range []string{"drive/안내.pdf.md", "drive/계약/명단.csv.md", "drive/같은 이름.txt [d-same1].md", "drive/같은 이름.txt [d-same2].md"} {
		if _, err := readDoc(s.data, gone); err == nil {
			t.Errorf("%s가 남아 있다", gone)
		}
		if known, _ := m.known(ctx, gone); known {
			t.Errorf("색인에 %s가 남아 있다", gone)
		}
	}

	// 받다가 실패한 것은 드라이브가 그대로여도 다음 확인 때 다시 받는다.
	fake.set("d-late", fakeFile{name: "늦은.txt", body: []byte("늦게 온 문서")})
	fake.refuse = http.StatusServiceUnavailable
	if got, want := run(), (tally{Failed: 1}); got != want {
		t.Fatalf("받기 실패 %+v, 기대 %+v", got, want)
	}
	if d := m.doc(t, sourceDrive, "늦은.txt"); d.State != stateFailed || !d.Retry || !strings.Contains(d.Detail, "503") {
		t.Fatalf("받기 실패 기록이 다르다: %+v", d)
	}
	fake.refuse = 0
	if got, want := run(), (tally{Converted: 1}); got != want {
		t.Fatalf("다시 받기 %+v, 기대 %+v", got, want)
	}
	if got := body(t, s, "drive/늦은.txt.md"); !strings.Contains(got, "늦게 온 문서") {
		t.Errorf("다시 받은 내용이 다르다:\n%s", got)
	}

	// 읽지 못하는 원본은 실패로 남고, 원본이 바뀔 때까지 다시 시도하지 않는다.
	fake.set("d-broken", fakeFile{name: "깨진.docx", body: []byte("PK\x03\x04 not a zip")})
	if got, want := run(), (tally{Failed: 1}); got != want {
		t.Fatalf("깨진 원본 %+v, 기대 %+v", got, want)
	}
	if d := m.doc(t, sourceDrive, "깨진.docx"); d.State != stateFailed || d.Retry {
		t.Fatalf("깨진 원본의 기록이 다르다: %+v", d)
	}
	if got := run(); got.changed() {
		t.Fatalf("깨진 원본을 다시 시도했다: %+v", got)
	}
	if temp, _ := filepath.Glob(filepath.Join(s.tmp, "*")); len(temp) != 0 {
		t.Errorf("임시 파일이 남았다: %v", temp)
	}
}

// gitServer는 git http-backend를 기본 인증 뒤에 세운 Git 원격이다.
func gitServer(t *testing.T, root string) *httptest.Server {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skip("git이 없어 건너뛴다")
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend가 없어 건너뛴다")
	}
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "mdman" || pass != testPassword {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=agent", "-c", "user.email=agent@test.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestGitSync(t *testing.T) {
	ctx := context.Background()
	s, m := newServer(t)
	check := func(status, detail string) tally {
		t.Helper()
		got, err := s.syncGit(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st, _ := m.source(ctx, sourceGit); st.Status != status || !strings.Contains(st.Detail, detail) {
			t.Fatalf("Git 상태 %q %q, 기대 %q %q", st.Status, st.Detail, status, detail)
		}
		return got
	}
	check(statusNoCredentials, "url")

	root := t.TempDir()
	srv := gitServer(t, root)
	runGit(t, root, "init", "-q", "--bare", "-b", "main", "docs.git")
	work := t.TempDir()
	runGit(t, work, "init", "-q", "-b", "main")
	write := func(name, text string) {
		t.Helper()
		full := filepath.Join(work, name)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	push := func(msg string) {
		t.Helper()
		runGit(t, work, "add", "-A")
		runGit(t, work, "commit", "-q", "-m", msg)
		runGit(t, work, "push", "-q", filepath.Join(root, "docs.git"), "main")
	}

	s.gitDir = secretDir(t, map[string]string{"url": srv.URL + "/docs.git", "username": "mdman", "password": testPassword})
	if got := check(statusOK, "커밋이 없다"); got.changed() {
		t.Fatalf("빈 저장소인데 %+v", got)
	}

	write("plan.md", "# 계획\n\n통문에 연결한다\n")
	write("notes/회의.md", "# 회의\n\n결정: 드라이브를 읽는다\n")
	write("code.go", "package main\n")
	push("첫 문서")
	if got, want := check(statusOK, "커밋 "), (tally{Indexed: 2}); got != want {
		t.Fatalf("첫 확인 %+v, 기대 %+v", got, want)
	}
	if got := body(t, s, "git/notes/회의.md"); got != "# 회의\n\n결정: 드라이브를 읽는다\n" {
		t.Errorf("내용이 다르다: %q", got)
	}
	d := m.doc(t, sourceGit, "plan.md")
	if d.State != stateReady || d.Path != "git/plan.md" || len(d.Revision) != 40 || d.OriginTime.IsZero() {
		t.Errorf("기록이 다르다: %+v", d)
	}
	if known, _ := m.known(ctx, "git/code.go"); known {
		t.Error("Markdown이 아닌 파일을 색인했다")
	}
	if got := check(statusOK, "커밋 "); got.changed() {
		t.Fatalf("바뀐 것이 없는데 %+v", got)
	}

	// 고치면 따라오고, 지우면 사라진다.
	write("plan.md", "# 계획\n\n통문에 연결했다\n")
	write("새 글.md", "새로 썼다\n")
	if err := os.Remove(filepath.Join(work, "notes", "회의.md")); err != nil {
		t.Fatal(err)
	}
	push("고침")
	if got, want := check(statusOK, "커밋 "), (tally{Indexed: 2, Removed: 1}); got != want {
		t.Fatalf("고친 뒤 확인 %+v, 기대 %+v", got, want)
	}
	if got := body(t, s, "git/plan.md"); !strings.Contains(got, "연결했다") {
		t.Errorf("고친 내용이 아니다: %q", got)
	}
	if _, err := readDoc(s.data, "git/notes/회의.md"); err == nil {
		t.Error("지운 문서가 남아 있다")
	}
	if after := m.doc(t, sourceGit, "plan.md"); after.Revision == d.Revision {
		t.Error("커밋 기록이 그대로다")
	}

	// 자격이 틀리면 지난번까지 모은 것은 그대로 두고 사유를 적는다.
	s.gitDir = secretDir(t, map[string]string{"url": srv.URL + "/docs.git", "username": "mdman", "password": "wrong"})
	check(statusError, "자격을 받지 않았다")
	if got := body(t, s, "git/plan.md"); !strings.Contains(got, "연결했다") {
		t.Errorf("확인에 실패했는데 문서가 사라졌다: %q", got)
	}
	st, _ := m.source(ctx, sourceGit)
	if strings.Contains(st.Detail, "wrong") || strings.Contains(st.Detail, srv.URL) {
		t.Errorf("사유에 자격이나 주소가 들어갔다: %q", st.Detail)
	}
}

func TestDoor(t *testing.T) {
	ctx := context.Background()
	s, m := newServer(t)
	now := time.Now().UTC()
	for path, text := range map[string]string{
		"git/plan.md":      "# 계획\n\n통문에 연결한다\nTODO: 인증서\n",
		"drive/계약/임대차.md":  "보증금은 일천만 원이다\n잔금은 3.14(금)에 낸다\n",
		"drive/empty.md":   "",
		"git/notes/log.md": "todo: 정리\n마지막 줄에는 줄바꿈이 없다",
	} {
		source, name, _ := strings.Cut(path, "/")
		if err := writeDoc(s.data, path, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if err := m.put(ctx, document{Source: source, Origin: name, Name: name, State: stateReady, Path: path, IndexedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	// 색인에 없는 파일은 디스크에 있어도 보여 주지 않는다.
	if err := os.WriteFile(filepath.Join(s.data, "outside.md"), []byte("밖의 파일"), 0o600); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewTLSServer(s.handler())
	t.Cleanup(web.Close)
	get := func(token, target string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, web.URL+target, nil)
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		res, err := web.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	// 인증 없는 열람은 어느 주소에서도 거절한다.
	for _, target := range []string{"/search?q=.", "/read?path=git/plan.md", "/report", "/", "/healthz"} {
		for _, token := range []string{"", "Bearer wrong", "Basic " + testToken, testToken, "Bearer " + testToken + "x", "Bearer "} {
			if code, text := get(token, target); code != http.StatusUnauthorized || strings.Contains(text, "계획") {
				t.Errorf("%s (%q): %d %q", target, token, code, text)
			}
		}
	}
	ok := "Bearer " + testToken
	q := func(pattern string, more ...string) string {
		v := url.Values{"q": {pattern}}
		for i := 0; i+1 < len(more); i += 2 {
			v.Set(more[i], more[i+1])
		}
		return "/search?" + v.Encode()
	}
	for _, c := range []struct{ title, target, want string }{
		{"낱말", q("통문"), "git/plan.md:3:통문에 연결한다\n"},
		{"정규식", q(`^(TODO|todo): `), "git/notes/log.md:1:todo: 정리\ngit/plan.md:4:TODO: 인증서\n"},
		{"대소문자 무시", q("todo", "ignore-case", "true"), "git/notes/log.md:1:todo: 정리\ngit/plan.md:4:TODO: 인증서\n"},
		{"대소문자 구분", q("todo"), "git/notes/log.md:1:todo: 정리\n"},
		{"글자 그대로", q("3.14(금)", "fixed", "true"), "drive/계약/임대차.md:2:잔금은 3.14(금)에 낸다\n"},
		{"경로로 좁히기", q(".", "path", "drive/계약", "files", "true"), "drive/계약/임대차.md\n"},
		{"문서 경로만", q("줄", "files", "true"), "git/notes/log.md\n"},
		{"줄바꿈 없는 마지막 줄", q("마지막"), "git/notes/log.md:2:마지막 줄에는 줄바꿈이 없다\n"},
		{"없는 낱말", q("없는낱말"), ""},
		{"색인 밖의 파일", q("밖의 파일"), ""},
	} {
		if code, text := get(ok, c.target); code != http.StatusOK || text != c.want {
			t.Errorf("%s: %d %q, 기대 %q", c.title, code, text, c.want)
		}
	}
	if code, text := get(ok, q("(")); code != http.StatusBadRequest || !strings.Contains(text, "정규식") {
		t.Errorf("잘못된 정규식: %d %q", code, text)
	}
	if code, text := get(ok, q("(", "fixed", "true")); code != http.StatusOK || text != "drive/계약/임대차.md:2:잔금은 3.14(금)에 낸다\n" {
		t.Errorf("글자 그대로 찾는 괄호: %d %q", code, text)
	}

	read := func(path, lines string) string {
		return "/read?" + url.Values{"path": {path}, "lines": {lines}}.Encode()
	}
	for _, c := range []struct {
		title, target string
		code          int
		want          string
	}{
		{"전체", read("git/plan.md", ""), 200, "# 계획\n\n통문에 연결한다\nTODO: 인증서\n"},
		{"줄 범위", read("git/plan.md", "3:4"), 200, "통문에 연결한다\nTODO: 인증서\n"},
		{"시작만", read("git/plan.md", "4:"), 200, "TODO: 인증서\n"},
		{"끝만", read("git/plan.md", ":1"), 200, "# 계획\n"},
		{"범위가 문서보다 길다", read("git/notes/log.md", "2:99"), 200, "마지막 줄에는 줄바꿈이 없다"},
		{"빈 문서", read("drive/empty.md", ""), 200, ""},
		{"잘못된 범위", read("git/plan.md", "4:1"), 400, ""},
		{"없는 문서", read("git/none.md", ""), 404, ""},
		{"폴더 밖", read("../outside.md", ""), 404, ""},
		{"폴더 밖으로 돌아가기", read("git/../../outside.md", ""), 404, ""},
		{"절대 경로", read("/etc/hostname", ""), 404, ""},
	} {
		code, text := get(ok, c.target)
		if code != c.code || code == 200 && text != c.want || code != 200 && strings.Contains(text, "밖의 파일") {
			t.Errorf("%s: %d %q", c.title, code, text)
		}
	}
	if code, text := get(ok, "/report"); code != 200 || !strings.Contains(text, "## 업무 수행 결과") || !strings.Contains(text, "## 사용자 결정 요청") {
		t.Errorf("보고: %d %q", code, text)
	}
	req, _ := http.NewRequest(http.MethodPost, web.URL+"/search?q=.", nil)
	req.Header.Set("Authorization", ok)
	if res, err := web.Client().Do(req); err != nil || res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST를 받았다: %v %v", res, err)
	}

	// 명령이 쓰는 길: 서버 인증서를 검증하고 토큰은 파일에서 읽는다.
	dir := t.TempDir()
	ca, tokenFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: web.Certificate().Raw}), 0o600)
	os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600)
	t.Setenv("MDMAN_URL", web.URL)
	t.Setenv("MDMAN_TOKEN_FILE", tokenFile)
	t.Setenv("MDMAN_CA_FILE", ca)
	var out bytes.Buffer
	if err := ask(ctx, "search", url.Values{"q": {"보증금"}}, &out); err != nil || out.String() != "drive/계약/임대차.md:1:보증금은 일천만 원이다\n" {
		t.Errorf("명령으로 검색: %v %q", err, out.String())
	}
	out.Reset()
	if err := ask(ctx, "read", url.Values{"path": {"git/none.md"}}, &out); err == nil || !strings.Contains(err.Error(), "문서가 없습니다") || out.Len() != 0 {
		t.Errorf("없는 문서 읽기: %v %q", err, out.String())
	}
	t.Setenv("MDMAN_CA_FILE", "")
	if err := ask(ctx, "search", url.Values{"q": {"보증금"}}, &out); err == nil || !strings.Contains(err.Error(), "인증서를 검증하지 못했습니다") {
		t.Errorf("모르는 인증서인데 접속했다: %v", err)
	}
	t.Setenv("MDMAN_CA_FILE", ca)
	os.WriteFile(tokenFile, []byte("wrong"), 0o600)
	if err := ask(ctx, "search", url.Values{"q": {"보증금"}}, &out); err == nil || !strings.Contains(err.Error(), "인증이 필요합니다") {
		t.Errorf("틀린 토큰인데 답했다: %v", err)
	}
	t.Setenv("MDMAN_URL", strings.Replace(web.URL, "https://", "http://", 1))
	if err := ask(ctx, "search", url.Values{"q": {"보증금"}}, &out); err == nil || !strings.Contains(err.Error(), "MDMAN_URL") {
		t.Errorf("평문 주소를 받았다: %v", err)
	}
}

func TestRepair(t *testing.T) {
	ctx := context.Background()
	s, m := newServer(t)
	now := time.Now().UTC()
	writeDoc(s.data, "git/kept.md", []byte("남는다"))
	m.put(ctx, document{Source: sourceGit, Origin: "kept.md", Name: "kept.md", State: stateReady, Path: "git/kept.md", IndexedAt: now})
	m.put(ctx, document{Source: sourceDrive, Origin: "id1", Name: "lost.pdf", State: stateReady, Path: "drive/lost.pdf.md", IndexedAt: now})
	m.put(ctx, document{Source: sourceDrive, Origin: "id2", Name: "scan.png", State: statePending, IndexedAt: now})
	m.mark(ctx, sourceGit, statusOK, "", "git-cursor", true, now)
	m.mark(ctx, sourceDrive, statusOK, "", "folder\n7", true, now)
	if err := s.repair(ctx); err != nil {
		t.Fatal(err)
	}
	if known, _ := m.known(ctx, "git/kept.md"); !known {
		t.Error("디스크에 있는 문서의 기록을 지웠다")
	}
	if known, _ := m.known(ctx, "drive/lost.pdf.md"); known {
		t.Error("디스크에 없는 문서의 기록이 남았다")
	}
	if docs, _ := m.bySource(ctx, sourceDrive); len(docs) != 1 {
		t.Errorf("드라이브 기록 %d건, 기대 1건", len(docs))
	}
	if st, _ := m.source(ctx, sourceDrive); st.Cursor != "" {
		t.Error("드라이브를 처음부터 다시 맞추게 하지 않았다")
	}
	if st, _ := m.source(ctx, sourceGit); st.Cursor != "git-cursor" {
		t.Error("멀쩡한 Git의 기준을 지웠다")
	}
}
