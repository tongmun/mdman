package web

import (
	"bytes"
	"html"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

const (
	maxRender = 1 << 20  // 한 번에 보여 줄 Markdown의 크기. 넘으면 줄 끝에서 자른다
	maxNest   = 32       // 한 줄에 겹친 인용과 목록의 깊이. 목록은 들여쓰기도 센다. 넘으면 바꾸지 않고 글자 그대로 보여 준다
	maxRun    = 1000     // 이어진 같은 기호의 수. 넘으면 바꾸지 않고 글자 그대로 보여 준다
	maxLine   = 64 << 10 // 한 줄의 바이트 수. 넘으면 바꾸지 않고 글자 그대로 보여 준다
	maxWork   = 1 << 29  // 문단마다 (기호 수 × 바이트 수)를 더한 값. 넘으면 바꾸지 않고 글자 그대로 보여 준다
	maxCells  = 1 << 18  // 표가 될 수 있는 문단마다 (줄 수 × 칸 수)를 더한 값. 넘으면 바꾸지 않고 글자 그대로 보여 준다
)

// render는 문서를 HTML로 바꾼다. 요소는 모두 여기와 goldmark가 만든 것이고 원문의 HTML은 글자로만 보인다.
// 링크는 허용한 꼴만 남기고 그림은 받아 오지 않는다.
func render(at, markdown string) (string, bool, error) {
	truncated := len(markdown) > maxRender
	if truncated {
		cut := strings.LastIndexByte(markdown[:maxRender], '\n') + 1
		if cut == 0 {
			cut = maxRender
		}
		markdown = strings.ToValidUTF8(markdown[:cut], "")
	}
	if tangled(markdown) || costly(markdown) {
		return "<pre>" + html.EscapeString(markdown) + "</pre>\n", truncated, nil
	}
	md := goldmark.New(
		goldmark.WithExtensions(extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
			extension.Strikethrough, extension.TaskList, extension.Linkify),
		goldmark.WithParserOptions(parser.WithAutoHeadingID()),
		goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(safe{path.Dir(at)}, 1))),
	)
	var out bytes.Buffer
	err := md.Convert([]byte(markdown), &out, parser.WithContext(parser.NewContext(parser.WithIDs(&ids{used: map[string]int{}}))))
	return out.String(), truncated, err
}

// tangled는 바꾸는 시간이나 메모리가 터무니없이 커지게 꾸민 줄이 있는지 본다.
func tangled(markdown string) bool {
	run, last := 0, rune(0)
	nest, pad, leading := 0, 0, true
	for i, r := range markdown {
		if r == '\n' {
			run, last, nest, pad, leading = 0, 0, 0, 0, true
			continue
		}
		if r == last {
			run++
		} else {
			run, last = 1, r
		}
		if run > maxRun && strings.ContainsRune("[]()!*_~`<>&\\", r) {
			return true
		}
		if !leading {
			continue
		}
		switch {
		case r == '>':
			nest++
		case r == '-' || r == '*' || r == '+' || r == '.' || r == ')':
			if i+1 < len(markdown) && (markdown[i+1] == ' ' || markdown[i+1] == '\t') {
				nest++
				// 들여쓴 목록은 여러 줄에 걸쳐 깊어진다. 들여쓰기 네 칸을 한 겹으로 친다.
				if nest+pad/4 > maxNest {
					return true
				}
			}
		case r == ' ':
			pad++
		case r == '\t':
			pad += 4
		case '0' <= r && r <= '9':
		default:
			leading = false
		}
		if nest > maxNest {
			return true
		}
	}
	return false
}

// costly는 바꾸는 일의 양이 상한을 넘는지 문서를 한 번만 훑어 어림한다.
// goldmark는 짝을 찾으려고 기호마다 문단의 나머지를 다시 훑는다. 그래서 일의 양은 문단의 기호 수와 크기의 곱을 따른다.
// 문단은 빈 줄에서 반드시 끝나므로 빈 줄 사이를 한 문단으로 친다. 실제보다 크게 잡힐 수는 있어도 작게 잡히지는 않는다.
func costly(markdown string) bool {
	// 표의 칸에 든 \| 는 문서 전체에서 서로 견준다.
	escaped := strings.Count(markdown, `\|`)
	work, cells := escaped*escaped, 0
	size, marks, lines, columns := 0, 0, 0, 0
	for rest := markdown; rest != ""; {
		line := rest
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			line = rest[:i+1]
		}
		rest = rest[len(line):]
		if len(line) > maxLine {
			return true
		}
		if strings.Trim(line, " \t\r\n") != "" {
			pipes := 0
			for i := range len(line) {
				switch line[i] {
				case '[', ']', '*', '_', '~', '`', '<':
					marks++
				case '|':
					pipes++
				}
			}
			size += len(line)
			lines++
			if pipes > 0 {
				columns = max(columns, pipes+1)
			}
			if rest != "" {
				continue
			}
		}
		work += marks * size
		cells += lines * columns
		if work > maxWork || cells > maxCells {
			return true
		}
		size, marks, lines, columns = 0, 0, 0, 0
	}
	return false
}

// ids는 제목의 id를 만든다. 앞말을 붙여 화면이 쓰는 이름과 겹치지 않게 한다.
type ids struct{ used map[string]int }

const idPrefix = "doc-"

func slug(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.M, r) || r == '-' || r == '_':
			return unicode.ToLower(r)
		case r == ' ':
			return '-'
		}
		return -1
	}, strings.TrimSpace(s))
}

func (s *ids) Generate(value []byte, _ ast.NodeKind) []byte {
	id := slug(string(value))
	if id == "" {
		id = "제목"
	}
	n := s.used[id]
	s.used[id]++
	if n > 0 {
		id += "-" + strconv.Itoa(n)
		s.used[id]++
	}
	return []byte(idPrefix + id)
}

func (s *ids) Put([]byte) {}

// safe는 링크, 그림, 원문의 HTML을 goldmark 대신 그린다. dir은 문서가 있는 폴더다.
type safe struct{ dir string }

func (s safe) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
	r.Register(ast.KindLink, s.link)
	r.Register(ast.KindAutoLink, s.autoLink)
	r.Register(ast.KindImage, s.image)
	r.Register(ast.KindHTMLBlock, s.htmlBlock)
	r.Register(ast.KindRawHTML, s.rawHTML)
}

// anchor는 링크의 여는 요소다. 허용하지 않는 주소면 빈 문자열이고, 그때는 글자만 보여 준다.
// 허용하는 것은 http, https, mailto와 이 문서 안의 제목, 다른 Markdown 문서다.
func (s safe) anchor(dest string) string {
	u, err := url.Parse(dest)
	if err != nil {
		return ""
	}
	switch {
	case (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil:
		return `<a href="` + html.EscapeString(u.String()) + `" target="_blank" rel="noopener noreferrer">`
	case u.Scheme == "mailto" && u.Opaque != "":
		return `<a href="` + html.EscapeString(u.String()) + `">`
	case u.Scheme != "" || u.Host != "" || u.Opaque != "":
		return ""
	case u.Path == "" && u.Fragment != "":
		return `<a href="#` + html.EscapeString(url.PathEscape(idPrefix+slug(u.Fragment))) + `">`
	case strings.HasSuffix(u.Path, ".md"):
		to := path.Join(s.dir, u.Path)
		if strings.HasPrefix(u.Path, "/") {
			to = strings.TrimPrefix(path.Clean(u.Path), "/")
		}
		if to == ".." || strings.HasPrefix(to, "../") {
			return ""
		}
		parts := strings.Split(to, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		return `<a href="#/` + html.EscapeString(strings.Join(parts, "/")) + `">`
	}
	return ""
}

func (s safe) link(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	open := s.anchor(string(n.(*ast.Link).Destination))
	switch {
	case open == "":
	case entering:
		w.WriteString(open)
	default:
		w.WriteString("</a>")
	}
	return ast.WalkContinue, nil
}

func (s safe) autoLink(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	l := n.(*ast.AutoLink)
	dest, label := string(l.URL(source)), html.EscapeString(string(l.Label(source)))
	if l.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(dest), "mailto:") {
		dest = "mailto:" + dest
	}
	if open := s.anchor(dest); open != "" {
		label = open + label + "</a>"
	}
	w.WriteString(label)
	return ast.WalkContinue, nil
}

// image는 그림 대신 설명만 보여 준다. 그림은 보관하지 않고, 바깥에서 받아 오면 누가 언제 읽었는지 새어 나간다.
func (s safe) image(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		w.WriteString(`<span class="picture">그림: `)
	} else {
		w.WriteString("</span>")
	}
	return ast.WalkContinue, nil
}

func (s safe) htmlBlock(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		b := n.(*ast.HTMLBlock)
		raw := string(b.Lines().Value(source))
		if b.HasClosure() {
			raw += string(b.ClosureLine.Value(source))
		}
		w.WriteString("<pre>" + html.EscapeString(raw) + "</pre>\n")
	}
	return ast.WalkSkipChildren, nil
}

func (s safe) rawHTML(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		raw := string(n.(*ast.RawHTML).Segments.Value(source))
		switch strings.ToLower(strings.ReplaceAll(raw, " ", "")) {
		case "<br>", "<br/>":
			// 표의 칸 안에서 줄을 바꾸는 유일한 길이라 이것만 뜻을 살린다.
			w.WriteString("<br>")
		default:
			w.WriteString(html.EscapeString(raw))
		}
	}
	return ast.WalkSkipChildren, nil
}
