package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	gofast "github.com/go-fast-docs/go-fast"
	core "github.com/go-fast-docs/go-fast-core"
	tm "github.com/tangine/tangine/go/pkg/tangine"

	"mdman/internal/tangdown/cli/services/policy"
)

type facts = map[string]any

// holds는 Tangdown 사안 하나가 성립하는지 본다.
func holds(c tm.Context, check func(tm.Context, tm.Backing) (float64, any)) bool {
	v, _ := check(c, nil)
	return v > 0
}

// judgment는 원본 하나에 대한 변환 정책의 판정이다.
type judgment struct {
	Again, Pending, Verbatim, Extract bool
}

// sourceExt는 정책에 넘길 확장자다. 구글 문서류는 이름과 상관없이 빈 문자열이다.
func sourceExt(f driveFile) string {
	if strings.HasPrefix(f.Mime, mimeNative) {
		return ""
	}
	return strings.ToLower(filepath.Ext(f.Name))
}

func judge(f driveFile, old document, known bool) judgment {
	c := tm.NewContext()
	c.Set("record", facts{"known": known, "same": known && old.Fingerprint == f.fingerprint(), "retry": known && old.Retry})
	c.Set("source", facts{"ext": sourceExt(f), "mime": f.Mime})
	return judgment{
		Again:    holds(c, policy.CheckingDasiByeonhwan),
		Pending:  holds(c, policy.CheckingOCRDaegiWonbon),
		Verbatim: holds(c, policy.CheckingGeudaeroDulMarkdown),
		Extract:  holds(c, policy.CheckingGeuljaChuchulDaesang),
	}
}

// outcome은 변환한 글자 수로 결과의 상태를 정한다.
func outcome(f driveFile, chars int) string {
	c := tm.NewContext()
	c.Set("source", facts{"ext": sourceExt(f), "mime": f.Mime})
	c.Set("result", facts{"chars": int64(chars)})
	switch {
	case holds(c, policy.CheckingGeuljaEopneunSeukaenbon):
		return statePending
	case holds(c, policy.CheckingBinByeonhwan):
		return stateEmpty
	}
	return stateReady
}

// 그림 자리를 나타내는 표기. 글자가 아니므로 세지 않는다. 스캔본은 변환하면 이것만 남는다.
// Markdown 그림 표기는 책상의 MDMan(park-jun-woo/mdman)의 onlyImages에서 가져왔고, 주석 꼴은 go-fast가 쓰는 것이다.
var imageRef = regexp.MustCompile(`!\[[^\]\n]*\]\([^()\n]*\)|<!--\s*image\s*-->`)

// countChars는 공백과 그림 표기를 뺀 글자 수를 센다.
func countChars(body string) int {
	n := 0
	for _, r := range imageRef.ReplaceAllString(body, "") {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// cleanBody는 변환 결과를 UTF-8 Markdown으로 다듬는다. BOM과 NUL을 빼고 줄 끝을 맞춘다.
// 책상의 MDMan(park-jun-woo/mdman)의 cleanBody에서 가져왔다.
func cleanBody(out string) (string, error) {
	if !utf8.ValidString(out) {
		return "", errors.New("변환 결과가 UTF-8이 아니다")
	}
	body := strings.TrimPrefix(out, "\uFEFF")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\x00", "")
	return body, nil
}

// extract는 글자를 뽑을 수 있는 원본을 go-fast로 읽어 Markdown으로 만든다. Python이나 모델을 쓰지 않는다.
// 책상의 MDMan(park-jun-woo/mdman)의 readFast에서 가져왔다.
func extract(ctx context.Context, f *os.File, size int64, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var reader gofast.Extractor
	doc, err := reader.Extract(ctx, f, size, &core.Options{Name: name, Workers: 2})
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("변환이 3분 안에 끝나지 않았다")
		}
		return "", errors.New("원본을 읽지 못했다(손상, 암호, 또는 알 수 없는 변형)")
	}
	if doc == nil {
		return "", errors.New("변환기가 문서를 돌려주지 않았다")
	}
	// 기본 렌더러는 시트 이름을 빼므로 시트마다 제목을 단다.
	if len(doc.Parts) > 0 && doc.Parts[0].Kind == core.PartSheet {
		var b strings.Builder
		for i := range doc.Parts {
			part := &doc.Parts[i]
			if part.Name != "" {
				fmt.Fprintf(&b, "## %s\n\n", strings.Join(strings.FieldsFunc(part.Name, func(r rune) bool { return r == '\n' || r == '\r' }), " "))
			}
			b.WriteString(part.Markdown())
			b.WriteString("\n\n")
		}
		return cleanBody(b.String())
	}
	return cleanBody(doc.Markdown())
}

// verbatim은 이미 Markdown인 원본을 그대로 읽는다.
func verbatim(f *os.File) (string, error) {
	b, err := io.ReadAll(io.LimitReader(f, maxMarkdown+1))
	if err != nil {
		return "", errors.New("받은 원본을 읽지 못했다")
	}
	if len(b) > maxMarkdown {
		return "", errors.New("Markdown이 16MiB보다 크다")
	}
	return cleanBody(string(b))
}
