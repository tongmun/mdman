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
// 글은 다 있고 본문 밖의 것만 빠졌으면 note에 적는다. 책상의 MDMan(park-jun-woo/mdman)의 readFast에서 가져왔다.
func extract(ctx context.Context, f *os.File, size int64, name string) (body, note string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	var reader gofast.Extractor
	// 글자만 있는 원본은 통째로 메모리에 오른다. UTF-16이어도 이 크기를 넘으면 Markdown의 상한을 넘는다.
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".csv", ".tsv":
		if size > 2*maxMarkdown {
			return "", "", errTooLong
		}
	}
	doc, err := reader.Extract(ctx, f, size, &core.Options{Name: name, Workers: 2, Limits: core.Limits{MaxTextBytes: maxExtract}})
	if err != nil {
		if ctx.Err() != nil {
			return "", "", errors.New("변환이 3분 안에 끝나지 않았다")
		}
		return "", "", errors.New("원본을 읽지 못했다(손상, 암호, 또는 알 수 없는 변형)")
	}
	if doc == nil {
		return "", "", errors.New("변환기가 문서를 돌려주지 않았다")
	}
	some, err := cuts(doc)
	if err != nil {
		return "", "", err
	}
	if some {
		note = trimmed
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
		body, err = fit(b.String())
		return body, note, err
	}
	body, err = fit(doc.Markdown())
	return body, note, err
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

// trimmed는 글이 다 있고 본문 밖의 것만 빠진 문서의 Detail이다.
const trimmed = "글은 다 있다. 그림, 제목, 문서 속성, 꾸밈 가운데 일부가 변환기의 상한에 걸려 빠졌다"

// spared는 go-fast가 상한에 걸렸다고 알리는 말 가운데 글이 빠지지 않는 것이다. 걸린 상한은 코드로 가를 수 없고 말에만 적힌다.
// 여기에 없는 말은 글이 빠진 것으로 본다. 변환기가 바뀌어 말이 달라져도 잘린 글을 온전한 것처럼 보관하지 않는다.
var spared = regexp.MustCompile(`^(?:the limit on decoded bytes \(Limits\.MaxDecodedBytes\) was reached; )?(?:` + strings.Join([]string{
	// 그림
	`pictures [^,]*$`,
	`the data of (?:some )?images `,
	`the sizes? of (?:\d+ )?images? `,
	`images (?:whose|of more|that|were given) `,
	`\d+ (?:data: )?images? (?:was|were|has|have) `,
	`the page has too many images to compare `,
	// 제목과 이름
	`the part name, made from a subject `,
	`chart and series titles longer `,
	`attachment file names longer `,
	`names longer `,
	// 문서 속성. Markdown에 적지 않는다
	`metadata values? (?:is |are )?longer |\d+ metadata values? (?:is|are) longer `,
	`(?:custom )?document propert(?:y|ies) |the document properties are cut off there$`,
	`(?:names of custom document properties|custom property names) longer `,
	`keywords past |user-defined properties past |meta elements of more than `,
	`the page (?:declares|has) more than \d+ (?:authors|keyword declarations)`,
	`the html element's lang is longer |the XMP metadata packet `,
	// 자리와 꾸밈. 글은 있다
	`elements are nested deeper [^;]*; the text is all there`,
	`.* not used as Loc\.(?:Anchor|PageLabel)`,
	`.* no anchor span: `,
	`identifiers longer than \d+ bytes are not given as the anchor `,
	`names of places longer than \d+ bytes are not anchors |the page's label is longer `,
	`\d+ code blocks? declares? a language `,
	`marked-content identifiers .*; their text is read `,
	`a grid of more than \d+ cells .*; its text is laid out `,
	`merged ranges of a sheet past \d+ were not read; their cells are given unmerged `,
	`(?:declared|pivot) tables of a sheet past .*; their cells are given as cells of the sheet `,
}, "|") + `)`)

// cuts는 상한에 걸려 글이 빠졌으면 그 까닭을, 본문 밖의 것만 빠졌으면 some을 돌려준다.
func cuts(doc *core.Document) (some bool, err error) {
	look := func(ws []core.Warning) {
		for _, w := range ws {
			switch {
			// 경고가 너무 많으면 뒤의 것은 수와 가장 무거운 정도만 남는다. 상한에 걸린 것이 그 안에 있을 수 있다.
			case w.Code == core.WarnWarningsOmitted && w.Severity == core.SeverityError:
				err = errCut
			case w.Code != core.WarnLimitExceeded:
			case strings.HasPrefix(w.Message, core.TextLimitMessage("")):
				err = errors.New("원본의 글자가 너무 많아 다 읽지 못한다")
			case spared.MatchString(w.Message):
				some = true
			default:
				err = errCut
			}
			if err != nil {
				return
			}
		}
	}
	look(doc.Warnings)
	for i := 0; i < len(doc.Parts) && err == nil; i++ {
		look(doc.Parts[i].Warnings)
	}
	for i := 0; i < len(doc.Children) && err == nil; i++ {
		if doc.Children[i] == nil {
			continue
		}
		var under bool
		under, err = cuts(doc.Children[i])
		some = some || under
	}
	return some, err
}

var errCut = errors.New("변환기의 상한(칸 수, 겹친 깊이 등)에 걸려 글이 빠진다")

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
