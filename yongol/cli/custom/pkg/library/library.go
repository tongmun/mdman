package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/storage"
)

// Config는 문서 보관소의 설정이다.
type Config struct {
	Data     string // Git 저장소와 임시 파일을 두는 폴더
	GitDir   string // origin의 자격: url, ssh-privatekey, known_hosts
	DriveDir string // 드라이브의 자격: credentials.json, folder_id
	Interval time.Duration
	// OnSync는 바뀐 것이 있는 확인이 끝날 때마다 결과와 건수를 받는다.
	OnSync func(outcome string, counts map[string]int64)
}

// Library는 문서를 Markdown으로 보관하고 찾아 준다.
type Library struct {
	store            index
	vault            *vault
	tmp              string
	gitDir, driveDir string
	interval         time.Duration
	onSync           func(string, map[string]int64)
	http             *http.Client
	close            func()

	mu      sync.Mutex // 저장소와 색인에 함께 쓰는 일을 하나씩 줄 세운다
	offline bool       // origin에 닿지 못했다. Run이 다시 닿을 때까지 Put이 기다리지 않게 한다
	stale   bool       // 색인이 Git과 다를 수 있다
}

const (
	CodeInvalid  = "invalid"
	CodeNotFound = "not-found"
	CodeRejected = "rejected"
)

// Refusal은 다시 해도 같은 업무상 거절이다.
type Refusal struct{ Code, Reason string }

func (r *Refusal) Error() string { return r.Reason }

func invalid(reason string) error { return &Refusal{CodeInvalid, reason} }

const (
	putWait  = time.Minute      // 낸 쪽을 기다리게 하는 push의 상한
	syncWait = 10 * time.Minute // Run에서 origin과 주고받는 상한
)

// Open은 보관소를 연다. origin에 닿지 못해도 열리고, 그 사실은 보고에 적힌다.
func Open(ctx context.Context, cfg Config) (*Library, error) {
	if cfg.Data == "" {
		return nil, errors.New("MDMAN_DATA를 지정하세요")
	}
	if cfg.Interval < 10*time.Second {
		return nil, errors.New("MDMAN_INTERVAL은 10s 이상의 기간이어야 합니다. 예: 5m")
	}
	db, err := openStore(ctx)
	if err != nil {
		return nil, err
	}
	l, err := open(ctx, cfg, db)
	if err != nil {
		db.close()
		return nil, err
	}
	l.close = db.close
	return l, nil
}

func open(ctx context.Context, cfg Config, ix index) (*Library, error) {
	l := &Library{store: ix, tmp: filepath.Join(cfg.Data, "tmp"), gitDir: cfg.GitDir, driveDir: cfg.DriveDir, interval: cfg.Interval,
		onSync: cfg.OnSync, http: &http.Client{Timeout: 30 * time.Minute}, close: func() {}, stale: true}
	if err := os.MkdirAll(l.tmp, 0o750); err != nil {
		return nil, errors.New("MDMAN_DATA 아래에 폴더를 만들지 못했습니다")
	}
	// 지난번에 받다 만 원본을 치운다.
	if left, err := filepath.Glob(filepath.Join(l.tmp, "source-*")); err == nil {
		for _, name := range left {
			os.Remove(name)
		}
	}
	var err error
	if l.vault, err = openVault(filepath.Join(cfg.Data, "repo"), time.Now()); err != nil {
		return nil, errors.New("MDMAN_DATA 아래의 Git 저장소를 열지 못했습니다")
	}
	if err := l.syncGit(ctx); err != nil {
		return nil, errors.New("색인과 Git 저장소를 맞춰 보지 못했습니다")
	}
	return l, nil
}

// Close는 색인과의 연결을 닫는다. Run이 돌아온 뒤에 부른다.
func (l *Library) Close() { l.close() }

// Run은 ctx가 끝날 때까지 밀린 push와 드라이브 확인을 되풀이한다.
func (l *Library) Run(ctx context.Context) {
	for {
		l.cycle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(l.interval):
		}
	}
}

// tally는 확인 한 번에서 바뀐 것을 센다.
type tally struct {
	Converted, Pending, Unsupported, Empty, Failed, Removed int64
}

func (t tally) changed() bool { return t != tally{} }

func (l *Library) cycle(ctx context.Context) {
	gitErr := l.syncGit(ctx)
	t, driveErr := l.syncDrive(ctx)
	if t.changed() {
		if err := l.syncGit(ctx); err != nil {
			gitErr = err
		}
	}
	if ctx.Err() != nil {
		return
	}
	if gitErr != nil || driveErr != nil {
		log.Print("확인 결과를 색인에 적지 못했다. PostgreSQL을 확인한다")
	}
	if !t.changed() {
		return
	}
	log.Printf("확인 끝. drive: 변환 %d, OCR 대기 %d, 지원 안 함 %d, 빈 문서 %d, 실패 %d, 삭제 %d",
		t.Converted, t.Pending, t.Unsupported, t.Empty, t.Failed, t.Removed)
	if l.onSync == nil {
		return
	}
	outcome := "success"
	if gitErr != nil || driveErr != nil {
		outcome = "failure"
	}
	l.onSync(outcome, map[string]int64{"converted": t.Converted, "ocr_pending": t.Pending, "unsupported": t.Unsupported,
		"empty": t.Empty, "failed": t.Failed, "removed": t.Removed})
}

// steady는 커밋한 뒤의 색인 쓰기에 쓴다. 부른 쪽이 그만두어도 커밋과 색인이 어긋난 채로 끝내지 않는다.
func steady(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

// syncGit은 이 저장소를 origin에 잇고, 밀린 커밋을 올리고, 색인을 Git에 맞춘다.
// origin의 문제는 상태로 적고, 색인의 문제만 오류로 돌려준다.
func (l *Library) syncGit(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.offline = false
	r, err := readRemote(l.gitDir)
	if err == nil {
		var moved bool
		moved, err = l.vault.align(ctx, r, syncWait)
		l.stale = l.stale || moved
	}
	// 디스크를 잃었는데 origin에도 닿지 못했으면 색인을 비우지 않고 origin이 돌아오기를 기다린다.
	if l.stale && (err == nil || errors.Is(err, errNoOrigin) || !l.vault.head().IsZero()) {
		if err := l.reconcile(ctx); err != nil {
			return err
		}
	}
	if err != nil {
		l.offline = true
		return l.note(ctx, err)
	}
	_, err = l.flush(ctx, r, syncWait)
	return err
}

// flush는 밀린 커밋을 올리고, 물린 문서와 origin의 상태를 색인에 적는다. l.mu를 쥐고 부른다.
func (l *Library) flush(ctx context.Context, r *remote, limit time.Duration) ([]refused, error) {
	before := l.vault.origin
	dropped, moved, pushErr := l.vault.flush(ctx, r, limit)
	l.offline = pushErr != nil
	l.stale = l.stale || moved || len(dropped) > 0
	c, cancel := steady(ctx)
	defer cancel()
	for _, d := range dropped {
		if err := l.withdraw(c, d); err != nil {
			return dropped, err
		}
	}
	if l.stale {
		if err := l.reconcile(c); err != nil {
			return dropped, err
		}
	}
	if pushErr != nil {
		return dropped, l.note(c, pushErr)
	}
	detail := "커밋이 없다"
	if h := l.vault.head(); !h.IsZero() {
		detail = "커밋 " + h.String()
	}
	return dropped, l.store.mark(c, sourceGit, statusOK, detail, "", l.vault.origin != before, time.Now().UTC())
}

// note는 origin의 문제와 아직 보내지 못한 커밋의 수를 적는다.
func (l *Library) note(ctx context.Context, problem error) error {
	c, cancel := steady(ctx)
	defer cancel()
	status, detail := statusError, problem.Error()
	if errors.Is(problem, errNoOrigin) {
		status = statusNoCredentials
	}
	if unsent, err := after(l.vault.open(), l.vault.origin, l.vault.head()); err == nil && len(unsent) > 0 {
		detail += fmt.Sprintf(". 보내지 못한 커밋 %d개", len(unsent))
	}
	return l.store.mark(c, sourceGit, status, detail, "", false, time.Now().UTC())
}

// withdraw는 origin이 받지 않아 물린 문서를 색인에 적는다. 앞 판이 있으면 앞 판을 계속 보여 준다.
func (l *Library) withdraw(ctx context.Context, r refused) error {
	st, head := l.vault.open(), l.vault.head()
	for _, e := range r.edits {
		if e.blob.IsZero() {
			continue
		}
		d, ok, err := l.store.byPath(ctx, e.path)
		if err != nil {
			return err
		}
		if !ok || d.Revision != e.blob.String() {
			continue
		}
		d.State, d.Path, d.Revision, d.Bytes, d.Retry = stateFailed, "", "", 0, false
		d.Detail = "origin이 받지 않아 보관하지 않았다: " + r.reason
		for _, at := range append([]edit{e}, r.edits...) {
			live, err := find(st, head, at.path)
			if err != nil {
				return err
			}
			if live.IsZero() || at.path != e.path && !at.blob.IsZero() {
				continue
			}
			d.State, d.Path, d.Revision = stateReady, at.path, live.String()
			d.Detail = "origin이 나중 판을 받지 않아 앞 판을 보여 준다: " + r.reason
			break
		}
		if err := l.store.put(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// reconcile은 Git을 기준으로 색인을 맞춘다. l.mu를 쥐고 부른다.
func (l *Library) reconcile(ctx context.Context) error {
	l.stale = true
	st := l.vault.open()
	files, err := listing(st, l.vault.head(), "")
	if err != nil {
		return err
	}
	docs, err := l.store.all(ctx)
	if err != nil {
		return err
	}
	live := make(map[string]plumbing.Hash, len(files))
	for _, f := range files {
		live[f.path] = f.blob
	}
	drive := false
	for _, d := range docs {
		if d.Path == "" {
			continue
		}
		if h, ok := live[d.Path]; ok && h.String() == d.Revision {
			delete(live, d.Path)
			continue
		}
		if err := l.store.remove(ctx, d.Source, d.Origin); err != nil {
			return err
		}
		drive = drive || d.Source == sourceDrive
	}
	now := time.Now().UTC()
	for _, f := range files {
		if _, ok := live[f.path]; !ok {
			continue
		}
		text, err := blobText(st, f.blob)
		if err != nil {
			return err
		}
		m, _ := split(string(text))
		d := document{Source: sourceGit, Origin: f.path, Name: f.path, Mime: "text/markdown", Fingerprint: f.blob.String(),
			State: stateReady, Path: f.path, Revision: f.blob.String(), IndexedAt: now, Bytes: int64(len(text))}
		if at, err := time.Parse(time.RFC3339, m.Time); err == nil {
			d.IndexedAt = at.UTC()
		}
		if name, ok := strings.CutPrefix(f.path, sourceDrive+"/"); ok {
			// 원본의 지문은 색인에만 있었다. 다시 변환해 보고, 내용이 같으면 새 판은 생기지 않는다.
			drive = true
			d.Source, d.Name, d.Mime, d.Fingerprint, d.Retry = sourceDrive, name, "", "", true
			if id, ok := strings.CutPrefix(m.Source, driveOrigin); ok {
				d.Origin = id
			}
		}
		if err := l.store.put(ctx, d); err != nil {
			return err
		}
	}
	if drive {
		if err := l.store.forget(ctx, sourceDrive); err != nil {
			return err
		}
	}
	l.stale = false
	return nil
}

// driveOrigin은 드라이브에서 온 문서의 출처 앞에 붙는다. 뒤는 파일 ID다.
const driveOrigin = "drive:"

// keep은 문서 하나를 커밋하고 색인에 적는다. 내용이 있던 것과 같으면 있던 판을 그대로 둔다. l.mu를 쥐고 부른다.
func (l *Library) keep(ctx context.Context, st storage.Storer, d document, m meta, content, message string) (document, bool, error) {
	head := l.vault.head()
	old, err := find(st, head, d.Path)
	if err != nil {
		return d, false, err
	}
	blob, size, now := old, int64(0), d.IndexedAt
	if !old.IsZero() {
		text, err := blobText(st, old)
		if err != nil {
			return d, false, err
		}
		was, rest := split(string(text))
		if rest != content || was.Source != m.Source {
			blob = plumbing.ZeroHash
		}
		size = int64(len(text))
		if at, err := time.Parse(time.RFC3339, was.Time); err == nil {
			now = at.UTC()
		}
	}
	changed := blob.IsZero()
	if changed {
		now = d.IndexedAt.UTC()
		m.Time = moment(now)
		text := []byte(compose(m, content))
		if blob, err = writeBlob(st, text); err != nil {
			return d, false, err
		}
		size = int64(len(text))
		next, err := commit(st, head, []edit{{d.Path, blob}}, message, now)
		if err != nil {
			return d, false, err
		}
		if err := l.vault.setHead(next); err != nil {
			return d, false, err
		}
	}
	d.State, d.Revision, d.Bytes, d.IndexedAt = stateReady, blob.String(), size, now
	if d.Source == sourceGit {
		d.Fingerprint = d.Revision
	}
	c, cancel := steady(ctx)
	defer cancel()
	if err := l.store.put(c, d); err != nil {
		l.stale = true
		return d, changed, errIndex
	}
	return d, changed, nil
}

var errIndex = errors.New("색인에 적지 못했다")

// PutResult는 문서 하나를 받은 결과다.
type PutResult struct {
	Path, Revision  string
	Changed, Pushed bool
}

// Put은 낸 Markdown을 정규화해 보관하고 origin에 올린다. 나중에 낸 것이 이긴다.
func (l *Library) Put(ctx context.Context, sender, path, markdown string) (PutResult, error) {
	var none PutResult
	if sender == "" || !utf8.ValidString(sender) {
		return none, invalid("낸 쪽을 알 수 없습니다")
	}
	text, err := normalize(markdown)
	if err != nil {
		return none, invalid("문서가 UTF-8이 아닙니다")
	}
	if len(text) > maxMarkdown {
		return none, invalid("Markdown이 16MiB보다 큽니다")
	}
	_, content := split(text)

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return none, err
	}
	st := l.vault.open()
	link, taken := false, false
	if safePath(path) {
		if link, taken, err = spot(st, l.vault.head(), path); err != nil {
			return none, errors.New("Git 저장소를 읽지 못했습니다")
		}
	}
	if !admitted(path, link, taken) {
		return none, invalid("그 경로에는 받지 않습니다. 문서 영역 안의 .md 상대 경로를 주세요. 절대 경로, .., .git, 링크, drive/ 아래, 폴더나 다른 문서와 겹치는 자리는 받지 않습니다")
	}
	// 색인에 닿지 않으면 커밋하기 전에 그만둔다.
	if _, _, err := l.store.byPath(ctx, path); err != nil {
		return none, errors.New("색인을 읽지 못했습니다")
	}
	d, changed, err := l.keep(ctx, st, document{Source: sourceGit, Origin: path, Name: path, Mime: "text/markdown", Path: path, IndexedAt: time.Now().UTC()},
		meta{Sender: sender}, content, "문서: "+path)
	if err != nil && !errors.Is(err, errIndex) {
		return none, errors.New("문서를 보관하지 못했습니다")
	}
	// 색인만 놓친 것은 받은 것이다. 다음 확인 때 Git을 기준으로 맞춘다.
	if r, err := readRemote(l.gitDir); err == nil && !l.offline {
		dropped, err := l.flush(ctx, r, putWait)
		if err != nil {
			log.Print("push 결과를 색인에 적지 못했다. PostgreSQL을 확인한다")
		}
		for _, x := range dropped {
			for _, e := range x.edits {
				if e.path == path && e.blob.String() == d.Revision {
					return none, &Refusal{CodeRejected, x.reason}
				}
			}
		}
	}
	there, err := find(l.vault.open(), l.vault.origin, path)
	return PutResult{Path: path, Revision: d.Revision, Changed: changed, Pushed: err == nil && there.String() == d.Revision}, nil
}

// Document는 읽은 문서다.
type Document struct {
	Path, Revision, Markdown string
	Truncated                bool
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

// nextLine은 줄바꿈까지의 첫 줄과 나머지를 가른다.
func nextLine(body []byte) (line, rest []byte) {
	if i := bytes.IndexByte(body, '\n'); i >= 0 {
		return body[:i+1], body[i+1:]
	}
	return body, nil
}

// Read는 문서 하나를 돌려준다. limit가 0보다 크면 그만큼에서 자른다.
func (l *Library) Read(ctx context.Context, path, lines string, limit int) (Document, error) {
	from, to, ok := span(lines)
	if !ok {
		return Document{}, invalid("줄 범위를 읽지 못했습니다. 예: 10:40, 10:, :40")
	}
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	st := l.vault.open()
	blob, err := find(st, l.vault.head(), path)
	if err == nil && blob.IsZero() {
		return Document{}, &Refusal{CodeNotFound, "그 경로의 문서가 없습니다"}
	}
	var body []byte
	if err == nil {
		body, err = blobText(st, blob)
	}
	if err != nil {
		return Document{}, errors.New("Git 저장소를 읽지 못했습니다")
	}
	d := Document{Path: path, Revision: blob.String()}
	var out strings.Builder
	left := limit
	for n := 1; len(body) > 0 && (to == 0 || n <= to); n++ {
		var line []byte
		line, body = nextLine(body)
		if n < from {
			continue
		}
		if limit > 0 {
			size := jsonSize(line)
			if size > left {
				d.Truncated = true
				if out.Len() == 0 {
					out.Write(cut(line, left))
				}
				break
			}
			left -= size
		}
		out.Write(line)
	}
	d.Markdown = out.String()
	return d, nil
}

// runeSize는 글자 하나를 HTML 이스케이프 없이 JSON 문자열에 적을 때의 크기다.
func runeSize(r rune, width int) int {
	switch {
	case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t':
		return 2
	case r < 0x20 || r == '\u2028' || r == '\u2029' || r == utf8.RuneError && width == 1:
		return 6
	}
	return width
}

func jsonSize(text []byte) int { n, _ := measure(text, -1); return n }

// cut은 JSON으로 적은 크기가 limit를 넘지 않는 앞부분이다.
func cut(text []byte, limit int) []byte { _, at := measure(text, limit); return text[:at] }

func measure(text []byte, limit int) (size, at int) {
	for at < len(text) {
		r, width := utf8.DecodeRune(text[at:])
		n := runeSize(r, width)
		if limit >= 0 && size+n > limit {
			break
		}
		size, at = size+n, at+width
	}
	return size, at
}

// Query는 찾을 것이다.
type Query struct {
	Pattern                  string
	IgnoreCase, Fixed, Files bool
	Path                     string
}

// Match는 맞은 줄 하나다. Files로 찾으면 Path만 있다.
type Match struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text,omitempty"`
}

const (
	maxPattern = 1 << 10
	maxText    = 4 << 10
	searchTime = 10 * time.Second
)

// runes는 긴 줄을 견주는 동안 시간 상한을 지키게 한다. 시간이 지나면 줄이 거기서 끝난 것처럼 군다.
type runes struct {
	text  []byte
	at, n int
	over  func() bool
	hit   bool
}

func (r *runes) ReadRune() (rune, int, error) {
	if r.n++; r.n%1024 == 0 && r.over() {
		r.hit = true
	}
	if r.hit || r.at >= len(r.text) {
		return 0, 0, io.EOF
	}
	c, w := utf8.DecodeRune(r.text[r.at:])
	r.at += w
	return c, w, nil
}

// Search는 문서를 경로 순으로 훑어 맞는 줄을 찾는다. limit는 결과를 JSON으로 적은 크기의 상한이다.
func (l *Library) Search(ctx context.Context, q Query, limit int) (matches []Match, truncated bool, err error) {
	return l.search(ctx, q, limit, time.Now().Add(searchTime))
}

func (l *Library) search(ctx context.Context, q Query, limit int, until time.Time) (matches []Match, truncated bool, err error) {
	if len(q.Pattern) > maxPattern {
		return nil, false, invalid("찾을 정규식이 1KiB보다 깁니다")
	}
	pattern := q.Pattern
	if q.Fixed {
		pattern = regexp.QuoteMeta(pattern)
	}
	if q.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, false, invalid("정규식을 읽지 못했습니다(RE2 문법): " + err.Error())
	}
	st := l.vault.open()
	files, err := listing(st, l.vault.head(), q.Path)
	if err != nil {
		return nil, false, errors.New("Git 저장소를 읽지 못했습니다")
	}
	over := func() bool { return ctx.Err() != nil || time.Now().After(until) }
	for _, f := range files {
		if over() {
			return matches, true, ctx.Err()
		}
		body, err := blobText(st, f.blob)
		if err != nil {
			return nil, false, errors.New("Git 저장소를 읽지 못했습니다")
		}
		for n := 1; len(body) > 0; n++ {
			var line []byte
			line, body = nextLine(body)
			line = bytes.TrimSuffix(line, []byte("\n"))
			if n%256 == 0 && over() {
				return matches, true, ctx.Err()
			}
			hit := false
			if len(line) <= maxText {
				hit = re.Match(line)
			} else {
				r := &runes{text: line, over: over}
				hit = re.MatchReader(r)
				if r.hit {
					return matches, true, ctx.Err()
				}
			}
			if !hit {
				continue
			}
			m, size := Match{Path: f.path}, len(`{"path":""},`)+jsonSize([]byte(f.path))
			if !q.Files {
				text := line
				if jsonSize(text) > maxText {
					text, truncated = cut(text, maxText), true
				}
				m.Line, m.Text = n, string(text)
				size += len(`,"line":,"text":""`) + len(strconv.Itoa(n)) + jsonSize(text)
			}
			if size > limit {
				return matches, true, nil
			}
			limit -= size
			matches = append(matches, m)
			if q.Files {
				break
			}
		}
	}
	return matches, truncated, nil
}

// Report는 어디까지 모았고 무엇이 남았는지 적는다. 색인만 읽는다.
func (l *Library) Report(ctx context.Context) (string, error) {
	text, err := l.summary(ctx, time.Now().UTC())
	if err != nil {
		return "", errors.New("색인을 읽지 못했습니다")
	}
	return text, nil
}
