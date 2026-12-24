package library

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newLibrary(t *testing.T, ix index, cfg Config) *Library {
	t.Helper()
	if cfg.Data == "" {
		cfg.Data = t.TempDir()
	}
	l, err := open(context.Background(), cfg, ix)
	if err != nil {
		t.Fatal(err)
	}
	return l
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

func body(t *testing.T, l *Library, path string) string {
	t.Helper()
	d, err := l.Read(context.Background(), path, "", 0)
	if err != nil {
		t.Fatalf("%s를 읽지 못했다: %v", path, err)
	}
	return d.Markdown
}

func missing(l *Library, path string) bool {
	_, err := l.Read(context.Background(), path, "", 0)
	return err != nil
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
	for name, want := range map[string]string{"a/b": "a_b", "..": "_", " ": "_", "보고서.pdf": "보고서.pdf", "a\\b\n": "a_b", ".git": "_.git", "GIT~1": "_GIT~1"} {
		if got := cleanName(name); got != want {
			t.Errorf("cleanName(%q) = %q, 기대 %q", name, got, want)
		}
	}
	got := drivePaths([]driveFile{{ID: "1234567890", rel: "a/x.pdf"}, {ID: "abcdefghij", rel: "a/x.pdf"}, {ID: "3", rel: "n.md"}, {ID: "4", rel: "n"}, {ID: "5", rel: "b.docx"}})
	for id, want := range map[string]string{"1234567890": "drive/a/x.pdf [1234567890].md", "abcdefghij": "drive/a/x.pdf [abcdefghij].md",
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
	m := newMemory()
	s := newLibrary(t, m, Config{})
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
	m := newMemory()
	s := newLibrary(t, m, Config{})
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
		"drive/계약/임대차.docx.md":         "보증금은 일천만 원이다",
		"drive/안내.pdf.md":              "Deposit due on Friday",
		"drive/메모.md":                  "# 메모\n\n할 일\n",
		"drive/회의록.md":                 "결정: 금요일 배포",
		"drive/예산.md":                  "## 2027",
		"drive/계약/명단.csv.md":           "준우",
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
		if !missing(s, gone) {
			t.Errorf("%s가 남아 있다", gone)
		}
		if _, known, _ := m.byPath(ctx, gone); known {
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
