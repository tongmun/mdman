package library

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// memory는 단위 시험에서 PostgreSQL 대신 쓰는 색인이다.
type memory struct {
	mu      sync.Mutex
	docs    map[string]document
	sources map[string]sourceState
	grants  map[[3]string]bool // source, origin, 전자우편
}

func newMemory() *memory {
	return &memory{docs: map[string]document{}, sources: map[string]sourceState{}, grants: map[[3]string]bool{}}
}

func (m *memory) granted(_ context.Context, email string) ([]document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []document
	for _, d := range m.docs {
		if d.State == stateReady && m.grants[[3]string{d.Source, d.Origin, email}] {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (m *memory) grantedPath(ctx context.Context, email, path string) (document, bool, error) {
	list, err := m.granted(ctx, email)
	for _, d := range list {
		if d.Path == path {
			return d, true, err
		}
	}
	return document{}, false, err
}

func (m *memory) bySource(_ context.Context, source string) (map[string]document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]document{}
	for _, d := range m.docs {
		if d.Source == source {
			out[d.Origin] = d
		}
	}
	return out, nil
}

func (m *memory) all(context.Context) ([]document, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []document
	for _, d := range m.docs {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Source+"\x00"+out[i].Name < out[j].Source+"\x00"+out[j].Name })
	return out, nil
}

func (m *memory) byPath(_ context.Context, path string) (document, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.docs {
		if d.Path == path {
			return d, true, nil
		}
	}
	return document{}, false, nil
}

func (m *memory) put(_ context.Context, d document) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if (d.State == stateReady) != (d.Path != "") {
		return fmt.Errorf("상태 %s와 경로 %q가 맞지 않는다", d.State, d.Path)
	}
	key := d.Source + "\x00" + d.Origin
	for k, other := range m.docs {
		if k != key && d.Path != "" && other.Path == d.Path {
			return fmt.Errorf("경로 %s가 겹친다", d.Path)
		}
	}
	m.docs[key] = d
	return nil
}

func (m *memory) remove(_ context.Context, source, origin string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.docs, source+"\x00"+origin)
	return nil
}

func (m *memory) source(_ context.Context, source string) (sourceState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.sources[source]
	st.Source = source
	return st, nil
}

func (m *memory) mark(_ context.Context, source, status, detail, cursor string, synced bool, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.sources[source]
	st.Source, st.Status, st.Detail, st.CheckedAt = source, status, detail, now
	if cursor != "" {
		st.Cursor = cursor
	}
	if synced {
		st.SyncedAt = now
	}
	m.sources[source] = st
	return nil
}

func (m *memory) forget(_ context.Context, source string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.sources[source]
	st.Cursor = ""
	m.sources[source] = st
	return nil
}

func (m *memory) doc(t *testing.T, source, name string) document {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.docs {
		if d.Source == source && d.Name == name {
			return d
		}
	}
	t.Fatalf("색인에 %s/%s가 없다", source, name)
	return document{}
}

// fakeFile은 가짜 드라이브의 파일 하나다.
type fakeFile struct {
	name, mime, parent, modified string
	body                         []byte
	exports                      map[string][]byte
}

// fakeDrive는 드라이브 API와 구글 인증 서버 가운데 MDMan이 쓰는 부분만 흉내 낸다.
type fakeDrive struct {
	mu      sync.Mutex
	key     *rsa.PrivateKey
	files   map[string]*fakeFile
	seq     int
	lists   int
	refuse  int // 0이 아니면 파일 내용을 이 상태 코드로 거절한다
	server  *httptest.Server
	problem string
}

var parentQuery = regexp.MustCompile(`^'([^']+)' in parents and trashed = false$`)

func newFakeDrive(t *testing.T) *fakeDrive {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDrive{key: key, files: map[string]*fakeFile{}, seq: 1}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

// credentials는 이 가짜 서버를 가리키는 서비스 계정 키다. 시험할 때마다 새로 만든다.
func (f *fakeDrive) credentials(t *testing.T) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(f.key)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "mdman@test.invalid",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": f.server.URL + "/token"})
	return out
}

func (f *fakeDrive) set(id string, file fakeFile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if file.parent == "" {
		file.parent = "root-folder"
	}
	f.seq++
	if file.modified == "" {
		file.modified = time.Date(2026, 12, 24, 0, 0, f.seq, 0, time.UTC).Format(time.RFC3339)
	}
	f.files[id] = &file
}

func (f *fakeDrive) drop(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	delete(f.files, id)
}

func (f *fakeDrive) fail(msg string) {
	if f.problem == "" {
		f.problem = msg
	}
}

func (f *fakeDrive) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/token" {
		f.grant(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer fake-access" {
		http.Error(w, `{"error":{"errors":[{"reason":"authError"}]}}`, http.StatusUnauthorized)
		return
	}
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	path := strings.TrimPrefix(r.URL.Path, "/drive/v3")
	q := r.URL.Query()
	switch {
	case path == "/changes/startPageToken":
		reply(map[string]string{"startPageToken": strconv.Itoa(f.seq)})
	case path == "/changes":
		since, _ := strconv.Atoi(q.Get("pageToken"))
		changes := []map[string]string{}
		if since < f.seq {
			changes = append(changes, map[string]string{"fileId": "changed"})
		}
		reply(map[string]any{"changes": changes, "newStartPageToken": strconv.Itoa(f.seq)})
	case path == "/files":
		m := parentQuery.FindStringSubmatch(q.Get("q"))
		if m == nil {
			f.fail("목록 질의가 예상과 다르다: " + q.Get("q"))
			http.Error(w, "bad q", http.StatusBadRequest)
			return
		}
		f.lists++
		var ids []string
		for id, file := range f.files {
			if file.parent == m[1] {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		list := []map[string]string{}
		for _, id := range ids {
			file := f.files[id]
			item := map[string]string{"id": id, "name": file.name, "mimeType": file.mime, "modifiedTime": file.modified}
			if !strings.HasPrefix(file.mime, mimeNative) {
				sum := sha256.Sum256(file.body)
				item["md5Checksum"] = fmt.Sprintf("%x", sum[:16])
				item["size"] = strconv.Itoa(len(file.body))
			}
			list = append(list, item)
		}
		reply(map[string]any{"files": list})
	case strings.HasPrefix(path, "/files/"):
		id, export := strings.CutSuffix(strings.TrimPrefix(path, "/files/"), "/export")
		file := f.files[id]
		if file == nil {
			http.Error(w, `{"error":{"errors":[{"reason":"notFound"}]}}`, http.StatusNotFound)
			return
		}
		if f.refuse != 0 {
			http.Error(w, `{"error":{"errors":[{"reason":"backendError"}]}}`, f.refuse)
			return
		}
		body := file.body
		if export {
			var ok bool
			if body, ok = file.exports[q.Get("mimeType")]; !ok {
				f.fail("내보낼 형식이 예상과 다르다: " + q.Get("mimeType"))
				http.Error(w, "bad export", http.StatusBadRequest)
				return
			}
		} else if q.Get("alt") != "media" {
			f.fail("내용 요청에 alt=media가 없다")
		}
		w.Write(body)
	default:
		f.fail("모르는 주소: " + r.URL.Path)
		http.NotFound(w, r)
	}
}

// grant는 서비스 계정의 서명과 읽기 전용 범위를 확인하고 접근 토큰을 준다.
func (f *fakeDrive) grant(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.PostFormValue("assertion"), ".")
	if r.PostFormValue("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || len(parts) != 3 {
		http.Error(w, "bad grant", http.StatusBadRequest)
		return
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var claims struct{ Scope, Aud, Iss string }
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	json.Unmarshal(raw, &claims)
	if claims.Scope != "https://www.googleapis.com/auth/drive.readonly" {
		f.fail("요청한 범위가 읽기 전용이 아니다: " + claims.Scope)
	}
	if claims.Aud != f.server.URL+"/token" || claims.Iss != "mdman@test.invalid" {
		f.fail("서명한 요청의 aud나 iss가 다르다")
	}
	json.NewEncoder(w).Encode(map[string]any{"access_token": "fake-access", "expires_in": 3600})
}

// pdfOf는 객체들로 작은 PDF를 만든다.
func pdfOf(objects ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var at []int
	for i, o := range objects {
		at = append(at, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range at {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.Bytes()
}

func stream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

// textPDF는 글자가 든 PDF다.
func textPDF(text string) []byte {
	return pdfOf("<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 400 144] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		stream("", "BT /F1 18 Tf 20 100 Td ("+text+") Tj ET"),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
}

// scanPDF는 그림 한 장만 있고 글자가 없는 PDF다. 스캔본을 흉내 낸다.
func scanPDF() []byte {
	return pdfOf("<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 400 144] /Contents 4 0 R /Resources << /XObject << /Im1 5 0 R >> >> >>",
		stream("", "q 400 0 0 144 0 0 cm /Im1 Do Q"),
		stream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8", "\x80"))
}

func zipOf(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	var names []string
	for name := range parts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(parts[name]))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// docx는 문단 하나가 든 워드 문서다.
func docx(t *testing.T, text string) []byte {
	return zipOf(t, map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
		"_rels/.rels":         `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`,
		"word/document.xml":   `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>` + text + `</w:t></w:r></w:p></w:body></w:document>`,
	})
}

// xlsx는 이름이 있는 시트 하나에 글자 칸 하나가 든 엑셀 문서다.
func xlsx(t *testing.T, sheet, text string) []byte {
	return zipOf(t, map[string]string{
		"[Content_Types].xml":        `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`,
		"_rels/.rels":                `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`,
		"xl/workbook.xml":            `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="` + sheet + `" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>` + text + `</t></is></c></row></sheetData></worksheet>`,
	})
}
