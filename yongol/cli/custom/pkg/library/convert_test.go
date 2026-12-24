package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		_, err = extract(context.Background(), f, size, name)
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
