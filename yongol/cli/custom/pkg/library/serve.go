package library

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"github.com/tongmun/tongmun/go/pkg/tongmun"
	// 이미지에 운영체제의 인증서 묶음이 없어도 구글과 Git 원격의 인증서를 검증할 수 있게 한다.
	_ "golang.org/x/crypto/x509roots/fallback"
)

type server struct {
	store            index
	data, tmp        string
	gitDir, driveDir string
	http             *http.Client
	token            [sha256.Size]byte
}

func setting(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// Serve는 두 원본을 주기적으로 확인해 Markdown을 모으고, 인증된 검색·읽기·보고 요청에 답한다.
func Serve(c tm.Context, _ tm.Backing) error {
	ctx, cancel := context.WithCancel(tm.GoContext(c))
	defer cancel()

	raw, err := os.ReadFile(os.Getenv("MDMAN_TOKEN_FILE"))
	token := strings.TrimSpace(string(raw))
	if err != nil || len(token) < 32 {
		return errors.New("MDMAN_TOKEN_FILE에 32자 이상의 토큰이 든 파일을 지정하세요. 인증 없이는 열지 않습니다")
	}
	cert, key := os.Getenv("MDMAN_TLS_CERT"), os.Getenv("MDMAN_TLS_KEY")
	if cert == "" || key == "" {
		return errors.New("MDMAN_TLS_CERT와 MDMAN_TLS_KEY를 지정하세요")
	}
	interval, err := time.ParseDuration(setting("MDMAN_INTERVAL", "5m"))
	if err != nil || interval < 10*time.Second {
		return errors.New("MDMAN_INTERVAL은 10s 이상의 기간이어야 합니다. 예: 5m")
	}
	s := &server{data: setting("MDMAN_DATA", "/data"), gitDir: os.Getenv("MDMAN_GIT_DIR"), driveDir: os.Getenv("MDMAN_DRIVE_DIR"),
		http: &http.Client{Timeout: 30 * time.Minute}, token: sha256.Sum256([]byte(token))}
	s.tmp = filepath.Join(s.data, "tmp")
	for _, dir := range []string{docsDir(s.data), s.tmp} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return errors.New("MDMAN_DATA 아래에 폴더를 만들지 못했습니다")
		}
	}
	// 지난번에 받다 만 원본을 치운다.
	if left, err := filepath.Glob(filepath.Join(s.tmp, "source-*")); err == nil {
		for _, name := range left {
			os.Remove(name)
		}
	}
	db, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer db.close()
	s.store = db
	if err := s.repair(ctx); err != nil {
		return errors.New("색인과 디스크를 맞춰 보지 못했습니다")
	}

	web := &http.Server{Addr: setting("MDMAN_LISTEN", ":8443"), Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute,
		MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0), TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13},
		BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { <-ctx.Done(); web.Close() }()
	go func() {
		for {
			s.cycle(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
			}
		}
	}()
	err = web.ListenAndServeTLS(cert, key)
	cancel()
	if !errors.Is(err, http.ErrServerClosed) {
		return errors.New("HTTPS를 열지 못했습니다. MDMAN_LISTEN과 인증서를 확인하세요")
	}
	return nil
}

// repair는 색인에는 있는데 디스크에 없는 Markdown을 찾아 그 기록을 지우고, 다음 확인 때 다시 맞추게 한다.
// 디스크만 잃었을 때 색인이 없는 문서를 가리키지 않게 한다.
func (s *server) repair(ctx context.Context) error {
	docs, err := s.store.all(ctx)
	if err != nil {
		return err
	}
	for _, d := range docs {
		if d.Path == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(docsDir(s.data), filepath.FromSlash(d.Path))); err == nil {
			continue
		}
		if err := s.store.remove(ctx, d.Source, d.Origin); err != nil {
			return err
		}
		if err := s.store.forget(ctx, d.Source); err != nil {
			return err
		}
	}
	return nil
}

// cycle은 두 원본을 한 번씩 확인하고, 바뀐 것이 있으면 결과를 묶어 통문에 알린다.
func (s *server) cycle(ctx context.Context) {
	git, gitErr := s.syncGit(ctx)
	drive, driveErr := s.syncDrive(ctx)
	if ctx.Err() != nil {
		return
	}
	if gitErr != nil || driveErr != nil {
		log.Print("확인 결과를 색인에 적지 못했다. PostgreSQL을 확인한다")
	}
	if !git.changed() && !drive.changed() {
		return
	}
	log.Printf("확인 끝. git: 색인 %d, 실패 %d, 삭제 %d. drive: 변환 %d, OCR 대기 %d, 지원 안 함 %d, 빈 문서 %d, 실패 %d, 삭제 %d",
		git.Indexed, git.Failed, git.Removed, drive.Converted, drive.Pending, drive.Unsupported, drive.Empty, drive.Failed, drive.Removed)
	result := "success"
	if gitErr != nil || driveErr != nil {
		result = "failure"
	}
	// 통문 세션은 TONGMUN_CLIENT_URL이 없으면 아무 일도 하지 않는다. 연결이 안 돼도 MDMan의 일은 계속한다.
	session := tongmun.Start(ctx, "mdman", "sync", func(error) { log.Print("통문에 결과를 알리지 못했다") })
	session.Report(result, map[string]int64{"indexed": git.Indexed, "converted": drive.Converted, "ocr_pending": drive.Pending,
		"unsupported": drive.Unsupported, "empty": drive.Empty, "failed": git.Failed + drive.Failed, "removed": git.Removed + drive.Removed})
	session.Close()
}

// handler는 토큰이 맞는 요청만 들여보낸다. 인증 없이 답하는 주소는 없다.
func (s *server) handler() http.Handler {
	next := http.NewServeMux()
	next.HandleFunc("GET /search", s.search)
	next.HandleFunc("GET /read", s.read)
	next.HandleFunc("GET /report", s.report)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		sum := sha256.Sum256([]byte(given))
		if !ok || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(sum[:], s.token[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "인증이 필요합니다", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func flag(r *http.Request, name string) bool {
	on, _ := strconv.ParseBool(r.URL.Query().Get(name))
	return on
}

// search는 읽을 수 있는 Markdown을 경로 순으로 훑어 정규식에 맞는 줄을 "경로:줄 번호:줄 내용"으로 쓴다.
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	pattern := q.Get("q")
	if flag(r, "fixed") {
		pattern = regexp.QuoteMeta(pattern)
	}
	if flag(r, "ignore-case") {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		http.Error(w, "정규식을 읽지 못했습니다(RE2 문법): "+err.Error(), http.StatusBadRequest)
		return
	}
	paths, err := s.store.readable(r.Context(), q.Get("path"))
	if err != nil {
		http.Error(w, "색인을 읽지 못했습니다", http.StatusServiceUnavailable)
		return
	}
	files := flag(r, "files")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	for _, p := range paths {
		if r.Context().Err() != nil {
			return
		}
		body, err := readDoc(s.data, p)
		if err != nil {
			continue
		}
		for n := 1; len(body) > 0; n++ {
			line := body
			if i := bytes.IndexByte(body, '\n'); i >= 0 {
				line, body = body[:i], body[i+1:]
			} else {
				body = nil
			}
			if !re.Match(line) {
				continue
			}
			if files {
				fmt.Fprintln(w, p)
				break
			}
			fmt.Fprintf(w, "%s:%d:%s\n", p, n, line)
		}
	}
}

// span은 "10:40", "10:", ":40" 꼴의 줄 범위를 읽는다. 0은 끝을 정하지 않았다는 뜻이다.
func span(raw string) (from, to int, ok bool) {
	if raw == "" {
		return 1, 0, true
	}
	a, b, found := strings.Cut(raw, ":")
	if !found {
		return 0, 0, false
	}
	from = 1
	var err error
	if a != "" {
		if from, err = strconv.Atoi(a); err != nil || from < 1 {
			return 0, 0, false
		}
	}
	if b != "" {
		if to, err = strconv.Atoi(b); err != nil || to < from {
			return 0, 0, false
		}
	}
	return from, to, true
}

// read는 색인에 있는 Markdown 하나를 쓴다. 색인에 없는 경로는 디스크를 보지 않고 거절한다.
func (s *server) read(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	from, to, ok := span(r.URL.Query().Get("lines"))
	if !ok {
		http.Error(w, "줄 범위를 읽지 못했습니다. 예: 10:40, 10:, :40", http.StatusBadRequest)
		return
	}
	known, err := s.store.known(r.Context(), p)
	if err != nil {
		http.Error(w, "색인을 읽지 못했습니다", http.StatusServiceUnavailable)
		return
	}
	var body []byte
	if known {
		body, err = readDoc(s.data, p)
	}
	if !known || err != nil {
		http.Error(w, "그 경로의 문서가 없습니다. mdman search --files 로 경로를 확인하세요", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	if from == 1 && to == 0 {
		w.Write(body)
		return
	}
	for n := 1; len(body) > 0 && (to == 0 || n <= to); n++ {
		line := body
		if i := bytes.IndexByte(body, '\n'); i >= 0 {
			line, body = body[:i+1], body[i+1:]
		} else {
			body = nil
		}
		if n >= from {
			w.Write(line)
		}
	}
}

func (s *server) report(w http.ResponseWriter, r *http.Request) {
	text, err := s.summary(r.Context(), time.Now().UTC())
	if err != nil {
		http.Error(w, "색인을 읽지 못했습니다", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, text)
}
