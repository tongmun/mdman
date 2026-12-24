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

	// wire를 쥔 쪽만 origin과 주고받고 이미 있는 커밋을 물리거나 다시 얹는다. mu보다 먼저 쥔다.
	wire chan struct{}
	// mu는 저장소와 색인에 함께 쓰는 일을 하나씩 줄 세운다. 네트워크를 기다리는 동안에는 쥐지 않는다.
	// 그래서 push하는 사이에도 끝에 새 커밋이 붙을 수 있다.
	mu      sync.Mutex
	offline bool                // origin에 닿지 못했다. Run이 다시 닿을 때까지 Put이 기다리지 않게 한다
	stale   bool                // 색인이 Git과 다를 수 있다
	litter  bool                // 물리거나 커밋하지 못한 문서의 객체가 저장소에 남아 있을 수 있다
	claims  map[*claim]struct{} // 결과를 기다리는 Put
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
	startWait = 20 * time.Second // 뜰 때 origin을 기다리는 상한. 다 못 하면 Run이 이어서 한다
	putWait   = time.Minute      // 낸 쪽을 기다리게 하는 상한
	syncWait  = 10 * time.Minute // origin과 한 번 주고받는 상한
)

// claim은 Put이 낸 판이 어떻게 됐는지다. 다른 쪽이 먼저 올리거나 물릴 수 있어 따로 적어 둔다.
type claim struct {
	edit
	sent, dropped bool
	reason        string
}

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
		onSync: cfg.OnSync, http: &http.Client{Timeout: 30 * time.Minute}, close: func() {}, stale: true, litter: true,
		wire: make(chan struct{}, 1), claims: map[*claim]struct{}{}}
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
	if err := l.syncGit(ctx, startWait); err != nil {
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
	gitErr := l.syncGit(ctx, 0)
	t, driveErr := l.syncDrive(ctx)
	if t.changed() {
		if err := l.syncGit(ctx, 0); err != nil {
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

// hold는 origin과 주고받을 차례를 기다린다. ctx가 먼저 끝나면 거짓이다.
func (l *Library) hold(ctx context.Context) bool {
	select {
	case l.wire <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (l *Library) release() { <-l.wire }

// syncGit은 이 저장소를 origin에 잇고, 밀린 커밋을 올리고, 색인을 Git에 맞춘다. wait가 0보다 크면 origin을 그만큼만 기다린다.
// origin의 문제는 상태로 적고, 색인의 문제만 오류로 돌려준다.
func (l *Library) syncGit(ctx context.Context, wait time.Duration) error {
	net := ctx
	if wait > 0 {
		c, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		net = c
	}
	if !l.hold(net) {
		return net.Err()
	}
	defer l.release()
	r, problem := readRemote(l.gitDir)
	if problem == nil {
		problem = l.align(net, r)
	}
	if errors.Is(problem, errIndex) {
		return problem
	}
	if err := l.refresh(ctx, problem); err != nil || problem != nil {
		return err
	}
	return l.flush(ctx, net, r)
}

// refresh는 origin과 이어 본 뒤 색인을 맞추고, 문제가 있었으면 적는다.
func (l *Library) refresh(ctx context.Context, problem error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.offline = problem != nil
	// 뜬 뒤 첫 번째이거나 지난번에 다 치우지 못했으면 다시 치운다.
	if l.litter {
		l.sweep()
	}
	// 디스크를 잃었는데 origin에도 닿지 못했으면 색인을 비우지 않고 origin이 돌아오기를 기다린다.
	if l.stale && (problem == nil || errors.Is(problem, errNoOrigin) || !l.vault.head().IsZero()) {
		if err := l.reconcile(ctx); err != nil {
			return err
		}
	}
	if problem != nil {
		return l.note(ctx, problem)
	}
	return nil
}

// align은 origin의 끝을 받아 와 이 저장소를 거기에 잇는다. l.wire를 쥐고 부른다.
func (l *Library) align(ctx context.Context, r *remote) error {
	tip, err := l.vault.fetch(ctx, r, syncWait)
	if err != nil {
		return err
	}
	// 받아 오는 사이에 붙은 커밋까지 보려고 여기서부터 잠근다.
	l.mu.Lock()
	defer l.mu.Unlock()
	next, gone, err := l.vault.attach(tip)
	if err != nil {
		return err
	}
	if next != l.vault.head() {
		if err := l.rewrite(ctx, next, gone); err != nil {
			return err
		}
	}
	// 가지를 먼저 옮긴다. 사이에 죽어도 보내지 못한 커밋이 많아 보일 뿐이다.
	return l.vault.setOrigin(tip)
}

// rewrite는 물린 문서를 색인에 적은 뒤에 가지를 옮긴다. 색인에 적지 못하면 가지를 그대로 두어,
// 받았다고 답한 문서가 아무 데도 적히지 않고 사라지는 일이 없게 한다. l.wire와 l.mu를 쥐고 부른다.
func (l *Library) rewrite(ctx context.Context, next plumbing.Hash, gone []refused) error {
	l.stale = true
	c, cancel := steady(ctx)
	defer cancel()
	for _, g := range gone {
		if err := l.withdraw(c, next, g); err != nil {
			return errIndex
		}
	}
	if err := l.vault.setHead(next); err != nil {
		return err
	}
	for _, g := range gone {
		l.tell(g.edits, func(w *claim) { w.dropped, w.reason = true, g.reason })
	}
	if len(gone) > 0 {
		l.sweep()
	}
	return nil
}

// sweep은 물린 문서의 객체를 저장소에서 치운다. 객체를 쓰고 가지에 다는 일은 모두 l.mu 안에서 하므로,
// l.mu를 쥐고 부르면 아직 달지 않은 객체를 지우지 않는다. 옛 커밋을 읽는 push와 겹치지 않게 l.wire도 쥔다.
func (l *Library) sweep() {
	err := l.vault.sweep()
	if l.litter = err != nil; l.litter {
		log.Print("물린 문서의 객체를 저장소에서 다 치우지 못했다. 다음 확인 때 다시 치운다")
	}
}

// tell은 그 판을 낸 Put에 결과를 적어 준다.
func (l *Library) tell(edits []edit, mark func(*claim)) {
	for w := range l.claims {
		for _, e := range edits {
			if e == w.edit {
				mark(w)
			}
		}
	}
}

// send는 보내지 못한 커밋을 앞에서부터 나누어 origin에 올린다. 훅이 거절하면 반씩 줄여 가며 걸린 커밋을 찾아 그것만 물리고
// 나머지는 계속 보낸다. 오류가 나면 남은 커밋을 지키고 돌아온다. l.wire를 쥐고 부른다.
func (l *Library) send(ctx context.Context, r *remote) error {
	aligned, most := false, 0
	for {
		l.mu.Lock()
		from, to := l.vault.origin, l.vault.head()
		l.mu.Unlock()
		steps, err := batch(l.vault.open(), from, to, most)
		if err != nil || len(steps) == 0 {
			return err
		}
		err = l.vault.push(ctx, r, steps[len(steps)-1].hash, syncWait)
		var no *declined
		switch {
		case err == nil:
			err, most = l.arrived(steps), 0
		case errors.As(err, &no) && len(steps) > 1:
			err, most = nil, len(steps)/2
		case errors.As(err, &no):
			// origin이 뒤로 갔으면 이 커밋이 아니라 함께 딸려 간 옛 커밋이 걸린 것일 수 있다. 맞춰 보고 달라졌으면 다시 고른다.
			most = 0
			if err = l.align(ctx, r); err != nil {
				break
			}
			l.mu.Lock()
			moved := l.vault.origin != from
			l.mu.Unlock()
			if !moved {
				err = l.unpick(ctx, steps[0], no.reason)
			}
		case errors.Is(err, errDiverged) && !aligned:
			aligned, most = true, 0
			err = l.align(ctx, r)
		}
		if err != nil {
			return err
		}
	}
}

func (l *Library) arrived(steps []step) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range steps {
		l.tell(s.edits, func(w *claim) { w.sent = true })
	}
	return l.vault.setOrigin(steps[len(steps)-1].hash)
}

// unpick은 origin이 거절한 맨 앞 커밋을 빼고 그 뒤의 것을 이어 붙인다. push하는 사이에 붙은 커밋도 함께 옮긴다.
func (l *Library) unpick(ctx context.Context, bad step, reason string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.vault.open()
	unsent, err := after(st, l.vault.origin, l.vault.head())
	if err != nil {
		return err
	}
	if len(unsent) == 0 || unsent[0] != bad.hash {
		return errDiverged
	}
	next, gone, err := replay(st, unsent[1:], l.vault.origin)
	if err != nil {
		return err
	}
	return l.rewrite(ctx, next, append([]refused{{bad.edits, reason}}, gone...))
}

// flush는 밀린 커밋을 올리고 origin의 상태를 색인에 적는다. net은 origin을 기다리는 한도다. l.wire를 쥐고 부른다.
func (l *Library) flush(ctx, net context.Context, r *remote) error {
	l.mu.Lock()
	before := l.vault.origin
	l.mu.Unlock()
	problem := l.send(net, r)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.offline = problem != nil && !errors.Is(problem, errIndex)
	c, cancel := steady(ctx)
	defer cancel()
	if l.stale {
		if err := l.reconcile(c); err != nil {
			return err
		}
	}
	if errors.Is(problem, errIndex) {
		return problem
	}
	if problem != nil {
		return l.note(c, problem)
	}
	detail := "커밋이 없다"
	if h := l.vault.head(); !h.IsZero() {
		detail = "커밋 " + h.String()
	}
	return l.store.mark(c, sourceGit, statusOK, detail, "", l.vault.origin != before, time.Now().UTC())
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

// withdraw는 물릴 문서를 색인에 적는다. head는 물린 뒤의 끝이다. 거기에 앞 판이 있으면 앞 판을 계속 보여 준다.
func (l *Library) withdraw(ctx context.Context, head plumbing.Hash, r refused) error {
	st := l.vault.open()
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
		d.Detail = "보관하지 않았다: " + r.reason
		for _, at := range append([]edit{e}, r.edits...) {
			live, err := find(st, head, at.path)
			if err != nil {
				return err
			}
			if live.IsZero() || at.path != e.path && !at.blob.IsZero() {
				continue
			}
			d.State, d.Path, d.Revision = stateReady, at.path, live.String()
			d.Detail = "나중 판을 보관하지 못해 앞 판을 보여 준다: " + r.reason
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
		// 커밋이 되지 못한 원문도 치운다.
		litter := l.litter
		l.litter = true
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
		l.litter = litter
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

	w, changed, online, err := l.accept(ctx, sender, path, content)
	if err != nil {
		return none, err
	}
	if r, err := readRemote(l.gitDir); err == nil && online {
		l.deliver(ctx, r)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.claims, w)
	if w.dropped {
		return none, &Refusal{CodeRejected, w.reason}
	}
	if !w.sent {
		there, err := find(l.vault.open(), l.vault.origin, path)
		w.sent = err == nil && there == w.blob
	}
	return PutResult{Path: path, Revision: w.blob.String(), Changed: changed, Pushed: w.sent}, nil
}

// deliver는 Put이 기다릴 수 있는 만큼 origin에 올려 본다.
func (l *Library) deliver(ctx context.Context, r *remote) {
	net, cancel := context.WithTimeout(ctx, putWait)
	defer cancel()
	held := l.hold(net)
	l.mu.Lock()
	online := !l.offline
	if !held {
		// 앞의 일이 이만큼 오래 걸리면 뒤의 Put은 기다리지 않는다. 앞의 일이 끝나면서 함께 올리고 이 표시도 고친다.
		l.offline = true
	}
	l.mu.Unlock()
	if !held {
		return
	}
	defer l.release()
	if online && l.flush(ctx, net, r) != nil {
		log.Print("push 결과를 색인에 적지 못했다. PostgreSQL을 확인한다")
	}
}

// accept는 문서를 커밋하고 색인에 적는다. online은 origin에 올려 볼 만한지다.
func (l *Library) accept(ctx context.Context, sender, path, content string) (w *claim, changed, online bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, false, false, err
	}
	st := l.vault.open()
	link, taken := false, false
	if safePath(path) {
		if link, taken, err = spot(st, l.vault.head(), path); err != nil {
			return nil, false, false, errors.New("Git 저장소를 읽지 못했습니다")
		}
	}
	if !admitted(path, link, taken) {
		return nil, false, false, invalid("그 경로에는 받지 않습니다. 문서 영역 안의 .md 상대 경로를 주세요. 절대 경로, .., Git의 이름(.git, .gitmodules, .gitattributes와 그 변형), 링크, drive/ 아래, 폴더나 다른 문서와 겹치는 자리는 받지 않습니다")
	}
	// 색인에 닿지 않으면 커밋하기 전에 그만둔다.
	if _, _, err := l.store.byPath(ctx, path); err != nil {
		return nil, false, false, errors.New("색인을 읽지 못했습니다")
	}
	d, changed, err := l.keep(ctx, st, document{Source: sourceGit, Origin: path, Name: path, Mime: "text/markdown", Path: path, IndexedAt: time.Now().UTC()},
		meta{Sender: sender}, content, "문서: "+path)
	if err != nil && !errors.Is(err, errIndex) {
		return nil, false, false, errors.New("문서를 보관하지 못했습니다")
	}
	// 색인만 놓친 것은 받은 것이다. 다음 확인 때 Git을 기준으로 맞춘다.
	w = &claim{edit: edit{path, plumbing.NewHash(d.Revision)}}
	l.claims[w] = struct{}{}
	return w, changed, !l.offline, nil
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

// steadily는 끝 커밋을 읽는다. 읽는 사이에 커밋이 물려 객체가 치워졌으면 새 끝에서 다시 읽는다.
func (l *Library) steadily(read func(st storage.Storer, head plumbing.Hash) error) error {
	for {
		head := l.vault.head()
		err := read(l.vault.open(), head)
		if err == nil || l.vault.head() == head {
			return err
		}
	}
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
	var blob plumbing.Hash
	var body []byte
	err := l.steadily(func(st storage.Storer, head plumbing.Hash) (err error) {
		if blob, err = find(st, head, path); err == nil && !blob.IsZero() {
			body, err = blobText(st, blob)
		}
		return err
	})
	if err == nil && blob.IsZero() {
		return Document{}, &Refusal{CodeNotFound, "그 경로의 문서가 없습니다"}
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
	checkEvery = 4 << 10 // 이만큼 견줄 때마다 시간을 본다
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
	var bad error
	err = l.steadily(func(st storage.Storer, head plumbing.Hash) error {
		var broken error
		matches, truncated, bad, broken = scan(ctx, st, head, q, re, limit, until)
		return broken
	})
	if err != nil {
		return nil, false, errors.New("Git 저장소를 읽지 못했습니다")
	}
	return matches, truncated, bad
}

// scan은 한 커밋의 문서를 훑는다. err는 부른 쪽이 그만둔 것이고 broken은 저장소를 읽지 못한 것이다.
func scan(ctx context.Context, st storage.Storer, head plumbing.Hash, q Query, re *regexp.Regexp, limit int, until time.Time) (matches []Match, truncated bool, err, broken error) {
	files, err := listing(st, head, q.Path)
	if err != nil {
		return nil, false, nil, err
	}
	seen := 0
	over := func() bool { return ctx.Err() != nil || time.Now().After(until) }
	for _, f := range files {
		if over() {
			return matches, true, ctx.Err(), nil
		}
		body, err := blobText(st, f.blob)
		if err != nil {
			return nil, false, nil, err
		}
		for n := 1; len(body) > 0; n++ {
			var line []byte
			line, body = nextLine(body)
			// 줄 수로 재면 긴 줄이 많을 때 늦는다.
			if seen += len(line); seen >= checkEvery {
				if seen = 0; over() {
					return matches, true, ctx.Err(), nil
				}
			}
			line = bytes.TrimSuffix(line, []byte("\n"))
			hit := false
			if len(line) <= maxText {
				hit = re.Match(line)
			} else {
				r := &runes{text: line, over: over}
				hit = re.MatchReader(r)
				if r.hit {
					return matches, true, ctx.Err(), nil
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
				return matches, true, nil, nil
			}
			limit -= size
			matches = append(matches, m)
			if q.Files {
				break
			}
		}
	}
	return matches, truncated, nil, nil
}

// Report는 어디까지 모았고 무엇이 남았는지 적는다. 색인만 읽는다.
func (l *Library) Report(ctx context.Context) (string, error) {
	text, err := l.summary(ctx, time.Now().UTC())
	if err != nil {
		return "", errors.New("색인을 읽지 못했습니다")
	}
	return text, nil
}
