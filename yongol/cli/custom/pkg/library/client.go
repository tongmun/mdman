package library

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

// ask는 서버에 요청 하나를 보내고 답을 out에 그대로 쓴다. 서버가 거절하면 그 사유를 오류로 돌려준다.
// 인증서 검증에 실패해도 검증을 끄거나 평문으로 다시 시도하지 않는다.
func ask(ctx context.Context, endpoint string, query url.Values, out io.Writer) error {
	base, err := url.Parse(os.Getenv("MDMAN_URL"))
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return errors.New("MDMAN_URL에 서버 주소를 지정하세요. 예: https://127.0.0.1:30844")
	}
	raw, err := os.ReadFile(os.Getenv("MDMAN_TOKEN_FILE"))
	token := strings.TrimSpace(string(raw))
	if err != nil || token == "" {
		return errors.New("MDMAN_TOKEN_FILE에 토큰이 든 파일을 지정하세요")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13}}
	if name := os.Getenv("MDMAN_CA_FILE"); name != "" {
		pem, err := os.ReadFile(name)
		roots := x509.NewCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return errors.New("MDMAN_CA_FILE의 인증서를 읽지 못했습니다")
		}
		transport.TLSClientConfig.RootCAs = roots
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.JoinPath(endpoint).String()+"?"+query.Encode(), nil)
	if err != nil {
		return errors.New("MDMAN_URL을 확인하세요")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := (&http.Client{Transport: transport, Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		var unknown x509.UnknownAuthorityError
		var name x509.HostnameError
		if errors.As(err, &unknown) || errors.As(err, &name) {
			return errors.New("서버 인증서를 검증하지 못했습니다. MDMAN_CA_FILE과 MDMAN_URL의 이름을 확인하세요")
		}
		return errors.New("MDMan 서버에 닿지 못했습니다. MDMAN_URL을 확인하세요")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
		return errors.New(strings.TrimSpace(string(msg)))
	}
	if _, err := io.Copy(out, res.Body); err != nil {
		return errors.New("답을 받다가 끊겼습니다")
	}
	return nil
}

// Search는 서버에 검색을 요청해 "경로:줄 번호:줄 내용"을 표준 출력에 쓴다.
func Search(c tm.Context, b tm.Backing) error {
	pattern, err := tm.Arg[string](c, b, "pattern")
	if err != nil {
		return errors.New("찾을 정규식을 주세요")
	}
	q := url.Values{"q": {pattern}}
	for _, name := range []string{"ignore-case", "fixed", "files"} {
		if on, err := tm.Arg[bool](c, b, name); err == nil && on {
			q.Set(name, strconv.FormatBool(on))
		}
	}
	if prefix, err := tm.Arg[string](c, b, "path"); err == nil && prefix != "" {
		q.Set("path", prefix)
	}
	return ask(tm.GoContext(c), "search", q, os.Stdout)
}

// Read는 서버에서 Markdown 하나를 받아 표준 출력에 쓴다.
func Read(c tm.Context, b tm.Backing) error {
	path, err := tm.Arg[string](c, b, "path")
	if err != nil {
		return errors.New("문서의 경로를 주세요")
	}
	q := url.Values{"path": {path}}
	if lines, err := tm.Arg[string](c, b, "lines"); err == nil && lines != "" {
		q.Set("lines", lines)
	}
	return ask(tm.GoContext(c), "read", q, os.Stdout)
}

// Report는 서버의 보고를 받아 표준 출력에 쓴다.
func Report(c tm.Context, _ tm.Backing) error {
	return ask(tm.GoContext(c), "report", url.Values{}, os.Stdout)
}

// Funcs는 Tangdown 업무가 부르는 함수다.
var Funcs = tm.Registry{
	"Serve":  {Fn: Serve, Usage: "in: {}\nout: {}\n"},
	"Search": {Fn: Search, Usage: "in: {pattern: string, ignore-case: boolean, fixed: boolean, files: boolean, path: string}\nout: {}\n"},
	"Read":   {Fn: Read, Usage: "in: {path: string, lines: string}\nout: {}\n"},
	"Report": {Fn: Report, Usage: "in: {}\nout: {}\n"},
}
