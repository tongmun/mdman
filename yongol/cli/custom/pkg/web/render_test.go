package web

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRenderIsSafe(t *testing.T) {
	allowed := regexp.MustCompile(`^/?(a|p|h[1-6]|ul|ol|li|pre|code|blockquote|table|thead|tbody|tr|th|td|em|strong|del|br|hr|input|span)$`)
	tag := regexp.MustCompile(`<(/?[A-Za-z][A-Za-z0-9]*)([^>]*)>`)
	href := regexp.MustCompile(`href="([^"]*)"`)
	for _, in := range []string{
		"<script>alert(1)</script>",
		"글 <img src=x onerror=alert(1)> 끝",
		"<div onclick=alert(1)>\n\n글\n\n</div>",
		"<svg/onload=alert(1)>",
		"<!-- 숨긴 글 --><iframe src=https://example.org></iframe>",
		"[a](javascript:alert(1)) [b](JaVaScRiPt:alert(1)) [c](java&#115;cript:alert(1)) [d](\tjavascript:alert(1))",
		"[a](data:text/html;base64,PHNjcmlwdD4=) [b](vbscript:x) [c](file:///etc/passwd) [d](//evil.example) [e](blob:x)",
		"<javascript:alert(1)>",
		"![그림](https://evil.example/pixel.png) ![x](data:image/svg+xml,<svg>)",
		`[a](https://example.org/"onmouseover="alert(1)) [b](https://example.org "제목\" onclick=\"x")`,
		"```\"><script>alert(1)</script>\nx\n```",
		"# <img src=x onerror=alert(1)>\n\n# \" onclick=\"alert(1)",
		"| a |\n|:-:|\n| <script>x</script> |",
		"[a]: javascript:alert(1)\n\n[a]",
		"[a](/api/tongmun/logout) [b](/erp/) [c](?x=1) [d](../../../etc/passwd) [e](https://user:pw@example.org/)",
		"<script>alert(1)</script> [a](javascript:alert(1)) " + strings.Repeat("가", maxLine),
		strings.Repeat("<img src=x onerror=alert(1)>\n", 1<<15),
	} {
		out, _, err := render("가/나.md", in)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range tag.FindAllStringSubmatch(out, -1) {
			if !allowed.MatchString(m[1]) || regexp.MustCompile(`(?i)\s(on\w+|style|src|srcset)\s*=`).MatchString(regexp.MustCompile(`"[^"]*"`).ReplaceAllString(m[2], `""`)) {
				t.Errorf("%q: 허용하지 않은 요소 %s\n%s", in, m[0], out)
			}
		}
		for _, m := range href.FindAllStringSubmatch(out, -1) {
			if !regexp.MustCompile(`^(https?://|mailto:|#)`).MatchString(m[1]) || strings.Contains(m[1], "@example.org/") {
				t.Errorf("%q: 허용하지 않은 주소 %s", in, m[1])
			}
		}
	}
}

func TestRenderKeepsMeaning(t *testing.T) {
	in := "# 제목 하나\n\n## 제목 하나\n\n[다음](다음%20글.md) [위](../위.md#절) [맨 위](/규정/휴가.md) [안](../../안.md) [밖](../../../밖.md) [절](#제목-하나) [집](https://example.org/a?b=1&c=2)\n\n" +
		"| 왼쪽 | 오른쪽 |\n|---|--:|\n| 한 줄<br>두 줄 | 3 |\n\n- [x] 한 일\n\n~~지움~~ ![약도](map.png)\n\nhttps://example.org/x\n"
	out, truncated, err := render("규정/세부/글.md", in)
	if err != nil || truncated {
		t.Fatal(err, truncated)
	}
	for _, want := range []string{`<h1 id="doc-제목-하나">`, `<h2 id="doc-제목-하나-1">`,
		`href="#/%EA%B7%9C%EC%A0%95/%EC%84%B8%EB%B6%80/%EB%8B%A4%EC%9D%8C%20%EA%B8%80.md"`, `href="#/%EA%B7%9C%EC%A0%95/%EC%9C%84.md"`,
		`href="#/%EA%B7%9C%EC%A0%95/%ED%9C%B4%EA%B0%80.md"`, `href="#/%EC%95%88.md"`, ` 밖 `, `href="#doc-%EC%A0%9C%EB%AA%A9-%ED%95%98%EB%82%98"`,
		`href="https://example.org/a?b=1&amp;c=2" target="_blank" rel="noopener noreferrer"`, `align="right"`, "한 줄<br>두 줄", "<del>지움</del>",
		`<span class="picture">그림: 약도</span>`, `<a href="https://example.org/x"`, `type="checkbox"`} {
		if !strings.Contains(out, want) {
			t.Errorf("%s가 없다\n%s", want, out)
		}
	}
}

// 꾸며 낸 문서가 서버를 오래 붙잡거나 메모리를 다 쓰지 않아야 한다.
func TestRenderBounds(t *testing.T) {
	for name, unit := range map[string]string{"인용": ">", "띄운 인용": "> ", "목록": "- ", "번호": "1. ", "대괄호": "[", "그림": "![", "링크": "[a](", "강조": "*a ", "별": "*", "섞은 강조": "*_",
		"역따옴표": "`a", "물결": "~", "꺾쇠": "<a ", "선언": "<!", "주석": "<!--", "표": "|a", "주소": "www.a", "메일": "a@", "정의": "[a]: x\n", "제목": "# 가\n", "단계 목록": "\n- a\n ", "엔티티": "&#", "링크 괄호": "[a](b", "빈 표": "a|b\n-|-\n"} {
		// 한 줄로 이은 것과 줄마다 나눈 것을 함께 본다. 문단은 여러 줄에 걸치므로 줄의 길이만으로는 막지 못한다.
		for _, u := range []string{unit, unit + "\n"} {
			began := time.Now()
			_, _, err := render("a.md", strings.Repeat(u, 2*maxRender/len(u)))
			if d := time.Since(began); err != nil || d > 5*time.Second {
				t.Errorf("%s %q: %s, %v", name, u, d, err)
			}
		}
	}
	for name, in := range map[string]string{
		"긴 줄":     strings.Repeat("가", maxLine),
		"여러 줄 기호": strings.Repeat("`a\n", 1<<15),
		"나눈 문단":   strings.Repeat(strings.Repeat("`a\n", 1<<12)+"\n", 1<<5),
		"넓은 표":    strings.Repeat("|a", 1<<12) + "\n" + strings.Repeat("|-", 1<<12) + "\n" + strings.Repeat("a\n", 1<<12),
		"막은 세로줄":  strings.Repeat("|`\\|`|\n\n", 1<<15),
		"깊은 들여쓰기": strings.Repeat(" ", 4*maxNest) + "- a\n",
	} {
		if out, _, err := render("a.md", in); err != nil || !strings.HasPrefix(out, "<pre>") {
			t.Errorf("%s: 글자 그대로 보여 주지 않았다, %v", name, err)
		}
	}
	// 상한 바로 아래의 문서는 바꾸되 오래 걸리지 않아야 한다.
	for name, in := range map[string]string{"역따옴표": strings.Repeat("`a\n", 13000), "강조": strings.Repeat("*a\n", 13000), "대괄호": strings.Repeat("[a\n", 13000)} {
		began := time.Now()
		out, _, err := render("a.md", in)
		if d := time.Since(began); err != nil || d > 5*time.Second || strings.HasPrefix(out, "<pre>") {
			t.Errorf("상한 아래 %s: %s, %v", name, d, err)
		}
	}
	// 링크가 많은 보통 문서는 상한에 걸리지 않아야 한다.
	in := "# 목록\n\n| 이름 | 글 |\n|---|---|\n" + strings.Repeat("| **가** | [문서](나/다.md) `코드` |\n", 500) + "\n" + strings.Repeat("- [문서](나/다.md) 설명\n  - 아래 항목\n", 500)
	if out, _, err := render("a.md", in); err != nil || !strings.Contains(out, "<table>") || strings.Count(out, "<a ") != 1000 {
		t.Errorf("보통 문서를 바꾸지 않았다, %v", err)
	}
	out, truncated, _ := render("a.md", strings.Repeat("가나다 라마바\n\n", maxRender/10))
	if !truncated || !strings.HasSuffix(out, "<p>가나다 라마바</p>\n") {
		t.Error("큰 문서를 줄 끝에서 자르지 않았다")
	}
}
