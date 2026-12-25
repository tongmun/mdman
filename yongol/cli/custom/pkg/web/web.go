// Package web은 통문이 넘긴 열람 요청에 답한다. 읽기만 한다. 문서의 권한은 library가 허용 관계로 판정한다.
package web

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"
	"github.com/tongmun/tongmun/go/pkg/ui"

	"mdman/pkg/library"
)

// 통문만 넣는 헤더다. 통문은 브라우저가 보낸 같은 이름의 헤더를 버린다.
const emailHeader = "X-Tongmun-Email"

//go:embed page.html
var pageTemplate string

// page는 통문 공통 꾸밈과 로고를 채운 화면이다. 보안 정책의 지문도 채운 뒤의 것으로 셈한다.
var page = ui.Render(pageTemplate)

// 화면의 스크립트와 꾸밈은 page의 것만 돈다. 문서에 무엇이 들었어도 실행되지 않고, 바깥의 그림이나 글꼴도 받지 않는다.
// 그림은 화면에 박아 넣은 로고와 파비콘(data:)만 받는다.
var policy = "default-src 'none'; script-src " + source("script") + "; style-src " + source("style") +
	"; img-src data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func source(tag string) string {
	_, rest, _ := strings.Cut(page, "<"+tag+">")
	body, _, _ := strings.Cut(rest, "</"+tag+">")
	sum := sha256.Sum256([]byte(body))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// shelf는 읽을 수 있는 문서를 내주는 곳이다. 실제로는 library.Library다.
type shelf interface {
	Folder(ctx context.Context, email, at string) (library.Folder, error)
	Open(ctx context.Context, email, at string) (library.Page, error)
	Find(ctx context.Context, email, text string) ([]library.Hit, bool, error)
}

var current atomic.Pointer[shelf]

// Use는 열람할 보관소를 정한다. nil이면 닫는다.
func Use(l *library.Library) {
	if l == nil {
		current.Store(nil)
		return
	}
	var s shelf = l
	current.Store(&s)
}

var errClosed = service.New(http.StatusServiceUnavailable, "unavailable", "잠시 뒤에 다시 시도하세요")

func open() (shelf, error) {
	if s := current.Load(); s != nil {
		return *s, nil
	}
	return nil, errClosed
}

// heavy는 본문을 통째로 읽는 일을 한 번에 둘까지만 한다. 큰 문서를 한꺼번에 열어 메모리 상한에 닿지 않게 한다.
var heavy = make(chan struct{}, 2)

func enter(ctx context.Context) error {
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case heavy <- struct{}{}:
		return nil
	case <-wait.Done():
		return errClosed
	}
}

func leave() { <-heavy }

// answer는 보관소의 거절과 고장을 응답으로 바꾼다. 까닭은 자세히 알려 주지 않는다.
func answer(err error) error {
	var no *library.Refusal
	switch {
	case errors.As(err, &no) && no.Code == library.CodeNotFound:
		return service.New(http.StatusNotFound, "not_found", no.Reason)
	case err != nil:
		return service.New(http.StatusInternalServerError, "internal", "문서를 읽지 못했습니다")
	}
	return nil
}

// reader는 통문이 확인한 전자우편이다. 헤더가 정확히 하나이고 전자우편의 꼴이어야 한다. 통문은 소문자로만 넣는다.
func reader(h http.Header) (string, bool) {
	list := h.Values(emailHeader)
	if len(list) != 1 {
		return "", false
	}
	s := list[0]
	for i := range len(s) {
		if s[i] <= ' ' || s[i] > '~' || 'A' <= s[i] && s[i] <= 'Z' {
			return "", false
		}
	}
	a, err := mail.ParseAddress(s)
	return s, err == nil && a.Address == s
}

// sameOrigin은 다른 출처의 화면이 부른 요청을 거른다. 주소를 직접 열거나 링크를 눌러 화면을 여는 것은 받는다.
// 통문도 같은 것을 먼저 본다.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Values("Origin")
	if len(origin) > 1 || len(origin) == 1 && !strings.EqualFold(origin[0], "https://"+r.Host) {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	return !strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
}

// Admit은 통문이 확인한 사용자의 요청만 들인다. 거절도 저장되지 않게 no-store를 먼저 적는다.
func Admit(c tm.Context, b tm.Backing) error {
	gc, _ := tm.GoContext(c).Value(gin.ContextKey).(*gin.Context)
	if gc == nil {
		return errors.New("HTTP 요청이 없습니다")
	}
	gc.Header("Cache-Control", "no-store")
	email, ok := reader(gc.Request.Header)
	if given, _ := b.Get(c, "email"); !ok || text(given) != email {
		return service.New(http.StatusUnauthorized, "unauthorized", "통문이 확인한 요청이 아닙니다")
	}
	if !sameOrigin(gc.Request) {
		return service.New(http.StatusForbidden, "forbidden", "다른 곳에서 부른 요청은 받지 않습니다")
	}
	return b.Set(c, "email", email)
}

// text는 명세가 넘긴 문자열이다. 적지 않은 선택 매개변수는 빈 문자열이다.
func text(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case *string:
		if s != nil {
			return *s
		}
	}
	return ""
}

func input(c tm.Context, b tm.Backing, name string) string {
	v, _ := b.Get(c, name)
	return text(v)
}

func set(c tm.Context, b tm.Backing, values map[string]any) error {
	for k, v := range values {
		if err := b.Set(c, k, v); err != nil {
			return err
		}
	}
	return nil
}

func entries(list []library.Entry) []any {
	out := make([]any, 0, len(list))
	for _, e := range list {
		out = append(out, map[string]any{"name": e.Name, "path": e.Path})
	}
	return out
}

// Page는 읽기 화면과 그 화면의 콘텐츠 보안 정책을 낸다.
func Page(c tm.Context, b tm.Backing) error {
	return set(c, b, map[string]any{"content": page, "policy": policy})
}

// Folder는 폴더 하나의 바로 아래를 낸다.
func Folder(c tm.Context, b tm.Backing) error {
	s, err := open()
	if err != nil {
		return err
	}
	f, err := s.Folder(tm.GoContext(c), input(c, b, "email"), input(c, b, "path"))
	if err != nil {
		return answer(err)
	}
	return set(c, b, map[string]any{"path": f.Path, "folders": entries(f.Folders), "documents": entries(f.Documents)})
}

// Search는 읽을 수 있는 문서에서 글자를 찾는다.
func Search(c tm.Context, b tm.Backing) error {
	s, err := open()
	if err != nil {
		return err
	}
	ctx := tm.GoContext(c)
	if err := enter(ctx); err != nil {
		return err
	}
	defer leave()
	hits, truncated, err := s.Find(ctx, input(c, b, "email"), input(c, b, "q"))
	if err != nil {
		return answer(err)
	}
	documents := make([]any, 0, len(hits))
	for _, h := range hits {
		documents = append(documents, map[string]any{"name": h.Name, "path": h.Path, "text": h.Text})
	}
	return set(c, b, map[string]any{"documents": documents, "truncated": truncated})
}

// Document는 문서 하나를 안전한 HTML로 바꿔 낸다.
func Document(c tm.Context, b tm.Backing) error {
	s, err := open()
	if err != nil {
		return err
	}
	ctx := tm.GoContext(c)
	if err := enter(ctx); err != nil {
		return err
	}
	defer leave()
	d, err := s.Open(ctx, input(c, b, "email"), input(c, b, "path"))
	if err != nil {
		return answer(err)
	}
	html, truncated, err := render(d.Path, d.Markdown)
	if err != nil {
		return answer(err)
	}
	return set(c, b, map[string]any{"name": d.Name, "path": d.Path, "updated-at": d.UpdatedAt.Format(time.RFC3339),
		"html": html, "truncated": truncated})
}

// Funcs는 TANGDOWN 문서가 부르는 함수다.
var Funcs = tm.Registry{
	"Admit":    {Fn: Admit, Usage: "in: {email: string}\nout: {email: string}\n"},
	"Page":     {Fn: Page, Usage: "in: {}\nout: {content: string, policy: string}\n"},
	"Folder":   {Fn: Folder, Usage: "in: {email: string, path: string}\nout: {path: string, folders: any, documents: any}\n"},
	"Search":   {Fn: Search, Usage: "in: {email: string, q: string}\nout: {documents: any, truncated: bool}\n"},
	"Document": {Fn: Document, Usage: "in: {email: string, path: string}\nout: {name: string, path: string, updated-at: string, html: string, truncated: bool}\n"},
}
