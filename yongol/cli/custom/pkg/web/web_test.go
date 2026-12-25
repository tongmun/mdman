package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReader(t *testing.T) {
	for _, c := range []struct {
		values []string
		ok     bool
	}{
		{[]string{"one@example.org"}, true},
		{nil, false},
		{[]string{""}, false},
		{[]string{"one@example.org", "one@example.org"}, false},
		{[]string{"one@example.org,two@example.org"}, false},
		{[]string{"One@example.org"}, false},
		{[]string{"<one@example.org>"}, false},
		{[]string{"one"}, false},
		{[]string{"one@example.org "}, false},
	} {
		h := http.Header{}
		for _, v := range c.values {
			h.Add(emailHeader, v)
		}
		if _, ok := reader(h); ok != c.ok {
			t.Errorf("%q: %v", c.values, ok)
		}
	}
}

func TestSameOrigin(t *testing.T) {
	for _, c := range []struct {
		path, origin, site, mode, dest string
		ok                             bool
	}{
		{"/api/mdman/folders", "", "", "", "", true},
		{"/api/mdman/folders", "https://tm.example.org", "same-origin", "cors", "empty", true},
		{"/api/mdman/folders", "https://evil.example", "", "", "", false},
		{"/api/mdman/folders", "null", "", "", "", false},
		{"/api/mdman/folders", "", "cross-site", "no-cors", "script", false},
		{"/api/mdman/folders", "", "same-site", "cors", "empty", false},
		{"/api/mdman/document", "", "cross-site", "navigate", "document", false},
		{"/mdman/", "", "cross-site", "navigate", "document", true},
		{"/mdman/", "", "cross-site", "navigate", "iframe", false},
	} {
		r := httptest.NewRequest("GET", "http://tm.example.org"+c.path, nil)
		for k, v := range map[string]string{"Origin": c.origin, "Sec-Fetch-Site": c.site, "Sec-Fetch-Mode": c.mode, "Sec-Fetch-Dest": c.dest} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if sameOrigin(r) != c.ok {
			t.Errorf("%+v", c)
		}
	}
}

// 화면은 밖에서 아무것도 받지 않고, 꾸밈과 스크립트가 보안 정책의 지문과 맞게 하나씩만 있어야 한다.
func TestPage(t *testing.T) {
	for _, tag := range []string{"<script>", "<style>"} {
		if strings.Count(page, tag) != 1 {
			t.Errorf("%s가 하나가 아니다", tag)
		}
	}
	for _, bad := range []string{"http://", "https://", "WebSocket", " style=", " onclick=", "@import", "url("} {
		if strings.Contains(page, bad) {
			t.Errorf("화면에 %q가 있다", bad)
		}
	}
	if !strings.Contains(page, `class="brand"`) || !strings.Contains(page, "--ink:") {
		t.Fatal("통문 홈 또는 공통 스타일 누락")
	}
	for _, left := range []string{"{{TONGMUN_", "/*TONGMUN_UI*/"} {
		if strings.Contains(page, left) {
			t.Errorf("화면에 채우지 않은 %q가 있다", left)
		}
	}
	if !strings.Contains(page, `<link rel="icon" type="image/png" sizes="1254x1254" href="data:image/png;base64,`) {
		t.Error("화면에 파비콘이 없다")
	}
	if strings.Contains(policy, "unsafe") || !strings.Contains(policy, "default-src 'none'") || !strings.Contains(policy, "; img-src data:;") {
		t.Error(policy)
	}
}
