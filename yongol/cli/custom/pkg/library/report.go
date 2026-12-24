package library

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func stamp(t time.Time) string {
	if t.IsZero() {
		return "없음"
	}
	return t.UTC().Format(time.RFC3339)
}

var sourceTitle = map[string]string{sourceGit: "낸 문서(Git)", sourceDrive: "구글 드라이브(원본을 변환한 것)"}

// summary는 공통 규격의 네 항목(업무 수행 결과, 문제점, 미처리 사항, 사용자 결정 요청)으로 보고를 쓴다.
// 색인만 읽는다. 확인이나 변환을 새로 하지 않는다.
func (s *Library) summary(ctx context.Context, now time.Time) (string, error) {
	docs, err := s.store.all(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "MDMan 보고 (%s)\n", stamp(now))

	b.WriteString("\n## 업무 수행 결과\n")
	var states []sourceState
	for _, source := range []string{sourceGit, sourceDrive} {
		st, err := s.store.source(ctx, source)
		if err != nil {
			return "", err
		}
		states = append(states, st)
		ready, newest := 0, time.Time{}
		for _, d := range docs {
			if d.Source == source && d.State == stateReady {
				ready++
				if d.IndexedAt.After(newest) {
					newest = d.IndexedAt
				}
			}
		}
		fmt.Fprintf(&b, "- %s: 읽을 수 있는 Markdown %d건. 마지막 확인 %s, 마지막 반영 %s", sourceTitle[source], ready, stamp(st.CheckedAt), stamp(st.SyncedAt))
		if st.Status == statusOK && st.Detail != "" {
			fmt.Fprintf(&b, " (%s)", st.Detail)
		}
		b.WriteString("\n")
	}

	b.WriteString("\n## 문제점\n")
	problems := 0
	for _, st := range states {
		switch st.Status {
		case "":
			fmt.Fprintf(&b, "- %s: 아직 한 번도 확인하지 않았다\n", sourceTitle[st.Source])
			problems++
		case statusNoCredentials:
			fmt.Fprintf(&b, "- %s: 자격 없음. %s. 이 원본은 확인하지 못했다\n", sourceTitle[st.Source], st.Detail)
			problems++
		case statusError:
			fmt.Fprintf(&b, "- %s: 확인 실패. %s. 지난번까지 모은 것은 그대로 있다\n", sourceTitle[st.Source], st.Detail)
			problems++
		}
	}
	problems += list(&b, docs, in(stateFailed), "보관하거나 변환하지 못함")
	problems += list(&b, docs, func(d document) bool { return d.State == stateReady && d.Detail != "" && d.Detail != trimmed }, "앞 판을 보여 주는 문서")
	problems += list(&b, docs, func(d document) bool { return d.State == stateReady && d.Detail == trimmed }, "본문 밖의 것이 일부 빠진 문서")
	if problems == 0 {
		b.WriteString("- 없음\n")
	}

	b.WriteString("\n## 미처리 사항\n")
	left := list(&b, docs, in(statePending), "OCR 대기")
	left += list(&b, docs, in(stateUnsupported), "지원하지 않는 형식")
	left += list(&b, docs, in(stateEmpty), "빈 문서")
	if left == 0 {
		b.WriteString("- 없음\n")
	}

	b.WriteString("\n## 사용자 결정 요청\n")
	asks := 0
	for _, st := range states {
		if st.Status == statusNoCredentials {
			fmt.Fprintf(&b, "- %s의 자격을 Secret으로 넣어 달라. 넣는 법은 README에 있다\n", sourceTitle[st.Source])
			asks++
		}
	}
	for _, d := range docs {
		if d.State == statePending {
			b.WriteString("- OCR 대기 문서를 어떻게 읽을지 정해 달라. MDMan은 OCR을 하지 않는다\n")
			asks++
			break
		}
	}
	if asks == 0 {
		b.WriteString("- 없음\n")
	}
	return b.String(), nil
}

func in(state string) func(document) bool {
	return func(d document) bool { return d.State == state }
}

// list는 고른 문서를 한 줄씩 쓰고 건수를 돌려준다.
func list(b *strings.Builder, docs []document, pick func(document) bool, title string) int {
	n := 0
	for _, d := range docs {
		if pick(d) {
			n++
		}
	}
	if n == 0 {
		return 0
	}
	fmt.Fprintf(b, "- %s %d건\n", title, n)
	for _, d := range docs {
		if pick(d) {
			fmt.Fprintf(b, "  - %s/%s: %s\n", d.Source, d.Name, strings.ReplaceAll(d.Detail, "\n", "\n    "))
		}
	}
	return n
}
