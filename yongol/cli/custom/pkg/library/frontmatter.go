package library

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// meta는 MDMan이 프런트매터의 mdman 항목에 적는 것이다. 모르는 것은 비워 두고 적지 않는다.
type meta struct {
	Source string // 출처. 드라이브에서 온 것은 "drive:<파일 ID>"
	Sender string // 낸 쪽
	Time   string // 이 판을 보관한 시각
}

// 이 길이를 넘는 프런트매터는 본문으로 본다.
const maxFrontmatter = 64 << 10

// MDMan이 쓴 mdman 항목. 이 꼴만 떼어 낸다. 다른 꼴의 mdman은 낸 쪽의 내용이다.
var (
	ownBlock = regexp.MustCompile(`\Amdman:\n(?:  (?:source|sender|time): "[^\n]*"\n)+`)
	ownLine  = regexp.MustCompile(`(?m)^  (source|sender|time): ("[^\n]*")$`)
)

// normalize는 UTF-8인지 보고 BOM을 떼고 줄바꿈을 LF로, 끝을 줄바꿈으로 맞춘다. 그 밖에는 손대지 않는다.
func normalize(text string) (string, error) {
	if !utf8.ValidString(text) {
		return "", errors.New("UTF-8이 아니다")
	}
	text = strings.TrimPrefix(text, "\uFEFF")
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text, nil
}

// split은 MDMan이 쓴 항목과 나머지 내용을 가른다. 나머지가 문서의 내용이고, 같은 내용인지는 이것으로 견준다.
func split(text string) (meta, string) {
	var m meta
	inner, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return m, text
	}
	own := ownBlock.FindString(inner)
	after := inner[len(own):]
	if own == "" || !strings.Contains("\n"+after, "\n---\n") {
		return m, text
	}
	for _, line := range ownLine.FindAllStringSubmatch(own, -1) {
		var value string
		if json.Unmarshal([]byte(line[2]), &value) != nil {
			return meta{}, text
		}
		switch line[1] {
		case "source":
			m.Source = value
		case "sender":
			m.Sender = value
		case "time":
			m.Time = value
		}
	}
	if rest, bare := strings.CutPrefix(after, "---\n"); bare {
		return m, rest
	}
	return m, "---\n" + after
}

// compose는 내용에 MDMan의 항목을 붙인다. 낸 쪽의 프런트매터가 있으면 글자 그대로 두고 같은 블록의 맨 위에 적는다.
// 같은 블록에 넣으면 YAML이 깨지는 것은 본문으로 보고 그 앞에 새 블록을 쓴다. 어느 쪽이든 split으로 되돌아온다.
func compose(m meta, rest string) string {
	var b strings.Builder
	b.WriteString("mdman:\n")
	for _, f := range [][2]string{{"source", m.Source}, {"sender", m.Sender}, {"time", m.Time}} {
		if f[1] != "" {
			quoted, _ := json.Marshal(f[1])
			b.WriteString("  " + f[0] + ": " + string(quoted) + "\n")
		}
	}
	own := b.String()
	if theirs := frontmatter(rest); theirs != "" && mergeable(own+theirs) && theirs[0] != ' ' && theirs[0] != '\t' {
		return "---\n" + own + strings.TrimPrefix(rest, "---\n")
	}
	return "---\n" + own + "---\n" + rest
}

// frontmatter는 문서 맨 위 블록의 안쪽을 돌려준다. 없으면 빈 문자열이다.
func frontmatter(text string) string {
	inner, ok := strings.CutPrefix(text, "---\n")
	end := strings.Index("\n"+inner, "\n---\n")
	if !ok || end < 1 || end > maxFrontmatter {
		return ""
	}
	return inner[:end]
}

// mergeable은 합친 블록이 mdman이 한 번만 나오는 YAML 사전 하나인지 본다.
func mergeable(block string) bool {
	for _, line := range strings.Split(block, "\n") {
		if strings.HasPrefix(line, "---") || strings.HasPrefix(line, "...") {
			return false
		}
	}
	var doc yaml.Node
	if yaml.Unmarshal([]byte(block), &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return false
	}
	keys := doc.Content[0].Content
	for i := 2; i < len(keys); i += 2 {
		if keys[i].Value == "mdman" {
			return false
		}
	}
	return len(keys) > 2
}

func moment(t time.Time) string { return t.UTC().Format(time.RFC3339) }
