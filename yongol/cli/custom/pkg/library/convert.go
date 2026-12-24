package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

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

// cleanBody는 변환 결과를 UTF-8 Markdown으로 다듬는다. 낸 문서와 같은 정규화에 더해 NUL을 뺀다.
// 책상의 MDMan(park-jun-woo/mdman)의 cleanBody에서 가져왔다.
func cleanBody(out string) (string, error) {
	body, err := normalize(strings.ReplaceAll(out, "\x00", ""))
	if err != nil {
		return "", errors.New("변환 결과가 UTF-8이 아니다")
	}
	return body, nil
}

// extract는 글자를 뽑을 수 있는 원본을 go-fast로 읽어 Markdown으로 만든다. Python이나 모델을 쓰지 않는다.
// 책상의 MDMan(park-jun-woo/mdman)의 readFast에서 가져왔다.
func extract(ctx context.Context, f *os.File, size int64, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var reader gofast.Extractor
	// 글자만 있는 원본은 통째로 메모리에 오른다. UTF-16이어도 이 크기를 넘으면 Markdown의 상한을 넘는다.
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".csv", ".tsv":
		if size > 2*maxMarkdown {
			return "", errTooLong
		}
	}
	doc, err := reader.Extract(ctx, f, size, &core.Options{Name: name, Workers: 2, Limits: core.Limits{MaxTextBytes: maxExtract}})
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("변환이 3분 안에 끝나지 않았다")
		}
		return "", errors.New("원본을 읽지 못했다(손상, 암호, 또는 알 수 없는 변형)")
	}
	if doc == nil {
		return "", errors.New("변환기가 문서를 돌려주지 않았다")
	}
	if cutShort(doc) {
		return "", errors.New("원본의 글자가 너무 많아 다 읽지 못한다")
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
		return fit(b.String())
	}
	return fit(doc.Markdown())
}

// maxExtract는 변환기가 메모리에 들고 있을 글자의 상한이다. 표의 칸과 문단마다 드는 몫도 변환기가 여기에 더해 센다.
var maxExtract int64 = 64 << 20

var errTooLong = errors.New("Markdown이 16MiB보다 크다")

func fit(body string) (string, error) {
	if len(body) > maxMarkdown {
		return "", errTooLong
	}
	return cleanBody(body)
}

// cutShort는 글자의 상한에 걸려 뒤가 잘렸는지 본다. 잘린 문서를 온전한 것처럼 보관하지 않으려는 것이다.
func cutShort(doc *core.Document) bool {
	over := func(w core.Warning) bool {
		return w.Code == core.WarnLimitExceeded && strings.HasPrefix(w.Message, core.TextLimitMessage(""))
	}
	return slices.ContainsFunc(doc.Warnings, over) ||
		slices.ContainsFunc(doc.Parts, func(p core.Part) bool { return slices.ContainsFunc(p.Warnings, over) }) ||
		slices.ContainsFunc(doc.Children, cutShort)
}

// verbatim은 이미 Markdown인 원본을 그대로 읽는다.
func verbatim(f *os.File) (string, error) {
	b, err := io.ReadAll(io.LimitReader(f, maxMarkdown+1))
	if err != nil {
		return "", errors.New("받은 원본을 읽지 못했다")
	}
	if len(b) > maxMarkdown {
		return "", errTooLong
	}
	return cleanBody(string(b))
}
