package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/go-fast-docs/go-fast-core"
)

// 메모리 상한(512Mi)을 지키려고 큰 원본을 일찍 그만둔다. 잘린 문서를 온전한 것처럼 보관하지 않는다.
func TestLargeSources(t *testing.T) {
	was := maxExtract
	maxExtract = 64 << 10
	t.Cleanup(func() { maxExtract = was })
	from := func(name string, body []byte, size int64) error {
		t.Helper()
		f, err := os.Create(filepath.Join(t.TempDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.Write(body); err != nil || size > 0 && f.Truncate(size) != nil {
			t.Fatal(err)
		}
		if size == 0 {
			size = int64(len(body))
		}
		_, _, err = extract(context.Background(), f, size, name)
		return err
	}
	long := strings.Repeat("긴 글 ", 20<<10)
	zipped := docx(t, long)
	if len(zipped) > 8<<10 {
		t.Fatalf("압축한 크기 %d", len(zipped))
	}
	for name, body := range map[string][]byte{"a.docx": zipped, "a.xlsx": xlsx(t, "표", long), "a.pdf": textPDF(strings.Repeat("word ", 20<<10)), "a.html": []byte("<p>" + long), "a.txt": []byte(long)} {
		if err := from(name, body, 0); err == nil || !strings.Contains(err.Error(), "너무 많아") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// 편지에 붙은 문서가 잘린 것도 안다.
	mail := "From: a@test.invalid\r\nSubject: x\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\nContent-Type: text/plain\r\n\r\nhi\r\n" +
		"--B\r\nContent-Type: text/html; charset=utf-8\r\nContent-Disposition: attachment; filename=a.html\r\n\r\n<p>" + strings.Repeat("word ", 20<<10) + "\r\n--B--\r\n"
	if err := from("a.eml", []byte(mail), 0); err == nil || !strings.Contains(err.Error(), "너무 많아") {
		t.Errorf("a.eml: %v", err)
	}
	if err := from("b.docx", docx(t, "짧은 글"), 0); err != nil {
		t.Error(err)
	}
	maxExtract = was
	if err := from("big.csv", nil, 2*maxMarkdown+1); err != errTooLong {
		t.Errorf("big.csv: %v", err)
	}
	if err := from("over.txt", []byte(strings.Repeat("0123456789abcde\n", 1<<20)+"끝\n"), 0); err != errTooLong {
		t.Errorf("over.txt: %v", err)
	}
}

// 글자 수가 아닌 상한에 걸려도 글이 빠졌으면 보관하지 않고, 글이 다 있으면 보관하되 빠진 것이 있다고 적는다.
func TestCutSources(t *testing.T) {
	ix, f := newMemory(), newFakeDrive(t)
	const word = "DEEP-TEXT"
	nest := func(open, end string) string { return strings.Repeat(open, 5000) + word + strings.Repeat(end, 5000) }
	for name, body := range map[string]string{
		"wide.csv":    strings.Repeat("x,", 20000) + word + "\n",
		"deep.rtf":    `{\rtf1\ansi before\par ` + nest("{", "}") + ` after\par}`,
		"deep.html":   "<p>before</p>" + nest("<div>", "</div>"),
		"subject.eml": "From: a@test.invalid\r\nSubject: " + strings.Repeat("s", 5000) + "\r\n\r\n" + word + "\r\n",
		"plain.csv":   "x," + word + "\n",
	} {
		f.set(name, fakeFile{name: name, body: []byte(body)})
	}
	var counts map[string]int64
	l := newLibrary(t, ix, Config{DriveDir: driveSecrets(t, f), OnSync: func(_ string, c map[string]int64) { counts = c }})
	l.cycle(context.Background())
	docs, err := ix.all(context.Background())
	if err != nil || len(docs) != 5 {
		t.Fatal(len(docs), err)
	}
	for _, d := range docs {
		switch d.Name {
		case "wide.csv", "deep.rtf":
			if d.State != stateFailed || d.Detail != errCut.Error() || d.Path != "" {
				t.Errorf("%s: 글이 빠졌는데 %s %q", d.Name, d.State, d.Detail)
			}
			continue
		case "plain.csv":
			if d.Detail != "" {
				t.Errorf("%s: %q", d.Name, d.Detail)
			}
		default:
			if d.Detail != trimmed {
				t.Errorf("%s: 빠진 것을 적지 않았다: %s %q", d.Name, d.State, d.Detail)
			}
		}
		if d.State != stateReady || !strings.Contains(body(t, l, d.Path), word) {
			t.Errorf("%s: 글이 있는데 보관하지 않았다: %s %q", d.Name, d.State, d.Detail)
		}
	}
	if counts["converted"] != 3 || counts["failed"] != 2 {
		t.Errorf("건수 %v", counts)
	}
	text, err := l.Report(context.Background())
	if err != nil || !strings.Contains(text, "본문 밖의 것이 일부 빠진 문서 2건") || strings.Contains(text, "앞 판을 보여 주는 문서") {
		t.Errorf("%v %s", err, text)
	}
}

// 변환기가 실제로 쓰는 말로 가른다.
func TestCutWarnings(t *testing.T) {
	limit := func(message string) core.Warning {
		return core.Warning{Code: core.WarnLimitExceeded, Severity: core.SeverityError, Message: message}
	}
	for _, c := range []struct {
		w          core.Warning
		some, lost bool
	}{
		{w: core.Warning{Code: core.WarnTextTrackedChanges}},
		{w: limit(core.DecodeLimitMessage("pictures from there on are named and not read")), some: true},
		{w: limit(core.DecodeLimitMessage("pictures were not read") + " (3 pictures)"), some: true},
		{w: limit(core.DecodeLimitMessage("the data of some images is not included")), some: true},
		{w: limit("chart and series titles longer than 4096 bytes were cut there (1 title, 9 bytes left out)"), some: true},
		{w: limit("document property values longer than 65536 bytes were cut there (1 value)"), some: true},
		{w: limit("1 element has an id (or an a its name) longer than 1024 bytes, not used as Loc.Anchor"), some: true},
		{w: limit(core.DecodeLimitMessage("pictures from there on are named and not read, and charts and equations are not read")), lost: true},
		{w: limit(core.DecodeLimitMessage("pictures past it have no data, and embedded objects past it are listed and not read")), lost: true},
		{w: limit("image descriptions longer than 4096 bytes are cut to 4096 (1 description)"), lost: true},
		{w: limit("names and labels longer than 4096 bytes (authors, names of sheets, shapes, tables, files and defined names, cell values) were cut there (1 name)"), lost: true},
		{w: limit("sheets past 1024 were not read (1 sheet)"), lost: true},
		{w: limit(core.DecodeLimitMessage("the sheet is cut off there")), lost: true},
		{w: limit("처음 보는 말"), lost: true},
		{w: core.Warning{Code: core.WarnWarningsOmitted, Severity: core.SeverityError}, lost: true},
		{w: core.Warning{Code: core.WarnWarningsOmitted, Severity: core.SeverityWarning}},
	} {
		in := []core.Warning{c.w}
		for _, doc := range []*core.Document{{Warnings: in}, {Parts: []core.Part{{}, {Warnings: in}}}, {Children: []*core.Document{{Warnings: in}}}} {
			if some, err := cuts(doc); (err != nil) != c.lost || !c.lost && some != c.some {
				t.Errorf("%s %q: some=%v err=%v", c.w.Code, c.w.Message, some, err)
			}
		}
	}
}
