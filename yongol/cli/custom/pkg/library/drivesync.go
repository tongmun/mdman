package library

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// reason은 오류를 보고에 적을 문장으로 바꾼다.
func reason(err error) string { return strings.TrimPrefix(err.Error(), errTransient.Error()+": ") }

// drivePaths는 드라이브 파일마다 Markdown을 둘 경로를 정한다. 같은 폴더에 같은 이름이 둘 이상이면
// 서로 덮어쓰지 않도록 그 파일들의 경로에 파일 ID의 앞 여덟 글자를 붙인다.
func drivePaths(files []driveFile) map[string]string {
	stem := func(f driveFile) string {
		if markdownName(f.rel) {
			return strings.TrimSuffix(f.rel, filepath.Ext(f.rel))
		}
		return f.rel
	}
	count := map[string]int{}
	for _, f := range files {
		count[stem(f)]++
	}
	out := make(map[string]string, len(files))
	for _, f := range files {
		p := stem(f)
		if count[p] > 1 {
			id := f.ID
			if len(id) > 8 {
				id = id[:8]
			}
			p += " [" + id + "]"
		}
		out[f.ID] = sourceDrive + "/" + p + ".md"
	}
	return out
}

// syncDrive는 지정한 드라이브 폴더의 원본을 색인에 맞춘다. 지난번 이후 바뀐 것이 없고 다시 받을 것도 없으면
// 폴더를 훑지 않는다.
func (s *Library) syncDrive(ctx context.Context) (tally, error) {
	var t tally
	now := time.Now().UTC()
	note := func(status, detail string) (tally, error) {
		return t, s.store.mark(ctx, sourceDrive, status, detail, "", false, now)
	}
	credentials, err := os.ReadFile(filepath.Join(s.driveDir, "credentials.json"))
	if s.driveDir == "" || err != nil {
		return note(statusNoCredentials, "드라이브 자격이 없다(Secret mdman-drive의 credentials.json)")
	}
	folder := secretValue(s.driveDir, "folder_id")
	if folder == "" {
		return note(statusNoCredentials, "읽을 폴더가 정해지지 않았다(Secret mdman-drive의 folder_id)")
	}
	drv, err := newDrive(credentials, secretValue(s.driveDir, "api_url"), s.http)
	if err != nil {
		return note(statusError, err.Error())
	}
	c, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()

	state, err := s.store.source(ctx, sourceDrive)
	if err != nil {
		return t, err
	}
	have, err := s.store.bySource(ctx, sourceDrive)
	if err != nil {
		return t, err
	}
	// cursor는 "폴더 ID 줄바꿈 변경 표식"이다. 폴더가 바뀌면 처음부터 다시 훑는다.
	oldFolder, token, _ := strings.Cut(state.Cursor, "\n")
	full := false
	for _, d := range have {
		full = full || d.Retry
	}
	if token == "" || oldFolder != folder {
		full = true
		token, err = drv.startToken(c)
	} else {
		var changed bool
		changed, token, err = drv.changedSince(c, token)
		full = full || changed
	}
	if err != nil {
		return note(statusError, reason(err))
	}
	cursor := folder + "\n" + token
	if !full {
		return t, s.store.mark(ctx, sourceDrive, statusOK, state.Detail, cursor, false, now)
	}
	files, err := drv.tree(c, folder)
	if err != nil {
		return note(statusError, reason(err))
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	paths := drivePaths(files)

	// 1. 드라이브에서 사라진 것을 지운다.
	present := make(map[string]bool, len(files))
	for _, f := range files {
		present[f.ID] = true
	}
	for id, old := range have {
		if present[id] {
			continue
		}
		if err := s.drop(old.Path); err != nil {
			return t, err
		}
		if err := s.store.remove(ctx, sourceDrive, id); err != nil {
			return t, err
		}
		delete(have, id)
		t.Removed++
	}

	// 2. 다시 변환할 것은 "차례를 기다린다"로 적어 둔다. 중간에 죽어도 다음 확인 때 이어 간다.
	// 옛 Markdown은 자리가 그대로면 새로 변환할 때까지 보여 주고, 자리가 바뀌었으면 치운다.
	var todo, moved []driveFile
	wait := func(f driveFile) error {
		old := have[f.ID]
		if old.Path != "" && old.Path == paths[f.ID] {
			old.Name, old.Detail, old.Retry = f.rel, "원본이 바뀌어 변환 차례를 기다린다", true
			have[f.ID] = old
			todo = append(todo, f)
			return s.store.put(ctx, old)
		}
		if err := s.drop(old.Path); err != nil {
			return err
		}
		d := document{Source: sourceDrive, Origin: f.ID, Name: f.rel, Mime: f.Mime, Fingerprint: f.fingerprint(),
			State: stateFailed, Detail: "변환 차례를 기다린다", IndexedAt: now, Retry: true}
		have[f.ID] = d
		todo = append(todo, f)
		return s.store.put(ctx, d)
	}
	for _, f := range files {
		old, known := have[f.ID]
		switch {
		case judge(f, old, known).Again:
			if err := wait(f); err != nil {
				return t, err
			}
		case old.Name != f.rel || (old.Path != "" && old.Path != paths[f.ID]):
			moved = append(moved, f)
		}
	}

	// 3. 이름이나 폴더만 바뀐 것은 Markdown을 옮긴다. 옮길 자리가 아직 차 있으면 다음 차례로 미루고,
	// 서로 자리를 바꾼 것처럼 끝내 풀리지 않으면 다시 변환한다.
	taken := map[string]bool{}
	for _, d := range have {
		if d.Path != "" {
			taken[d.Path] = true
		}
	}
	for progress := true; progress && len(moved) > 0; {
		progress = false
		var rest []driveFile
		for _, f := range moved {
			old, want := have[f.ID], paths[f.ID]
			if old.Path == "" {
				want = ""
			} else if old.Path != want {
				if taken[want] {
					rest = append(rest, f)
					continue
				}
				if err := s.move(old.Path, want); err != nil {
					rest = append(rest, f)
					continue
				}
				delete(taken, old.Path)
				taken[want] = true
			}
			old.Name, old.Path = f.rel, want
			if err := s.store.put(ctx, old); err != nil {
				return t, err
			}
			have[f.ID] = old
			progress = true
		}
		moved = rest
	}
	for _, f := range moved {
		if err := wait(f); err != nil {
			return t, err
		}
	}

	// 4. 하나씩 받아서 변환한다.
	for _, f := range todo {
		if c.Err() != nil {
			return note(statusError, "드라이브 확인이 6시간 안에 끝나지 않았다. 다음 확인 때 이어 간다")
		}
		d := have[f.ID]
		d.Detail, d.Retry, d.Fingerprint = "변환을 시작했으나 끝내지 못했다", false, f.fingerprint()
		if err := s.store.put(ctx, d); err != nil {
			return t, err
		}
		if d, err = s.settle(ctx, d, func() (document, string) { return s.convert(c, drv, f, paths[f.ID], now) }); err != nil {
			return t, err
		}
		switch {
		case d.Detail == "":
			t.Converted++
		case d.State == statePending:
			t.Pending++
		case d.State == stateUnsupported:
			t.Unsupported++
		case d.State == stateEmpty:
			t.Empty++
		default:
			t.Failed++
		}
	}
	return t, s.store.mark(ctx, sourceDrive, statusOK, "폴더 "+folder, cursor, true, now)
}

// drop은 변환본 하나를 저장소에서 지운다.
func (s *Library) drop(p string) error {
	if p == "" {
		return nil
	}
	return s.commit([]edit{{path: p}}, "드라이브에서 사라짐: "+p)
}

func (s *Library) move(from, to string) error {
	blob, err := find(s.vault.open(), s.vault.head(), from)
	if err != nil {
		return err
	}
	if blob.IsZero() {
		return os.ErrNotExist
	}
	return s.commit([]edit{{path: from}, {to, blob}}, "드라이브에서 옮김: "+to)
}

func (s *Library) commit(edits []edit, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := commit(s.vault.open(), s.vault.head(), edits, message, time.Now())
	if err != nil {
		return err
	}
	return s.vault.setHead(next)
}

// settle은 변환한 결과를 저장소와 색인에 함께 적는다. 다시 해 볼 만한 실패면 옛 Markdown을 그대로 두고,
// 그 밖에 읽을 것이 나오지 않았으면 이제 원본과 다른 옛 Markdown을 치운다.
func (s *Library) settle(ctx context.Context, old document, convert func() (document, string)) (document, error) {
	d, body := convert()
	if d.State == stateReady {
		s.mu.Lock()
		defer s.mu.Unlock()
		kept, _, err := s.keep(ctx, s.vault.open(), d, meta{Source: driveOrigin + d.Origin}, body, "드라이브 변환: "+d.Path)
		if err == nil || errors.Is(err, errIndex) {
			return kept, err
		}
		d.State, d.Path, d.Detail, d.Retry = stateFailed, "", "Markdown을 두지 못했다", true
		s.stale = true
		return d, s.store.put(ctx, d)
	}
	if d.Retry && old.Path != "" {
		old.Detail, old.Retry = d.Detail, true
		return old, s.store.put(ctx, old)
	}
	if err := s.drop(old.Path); err != nil {
		return d, err
	}
	return d, s.store.put(ctx, d)
}

// convert는 원본 하나를 정책대로 다루고 색인에 적을 기록과 Markdown을 돌려준다.
func (s *Library) convert(ctx context.Context, drv *drive, f driveFile, want string, now time.Time) (document, string) {
	d := document{Source: sourceDrive, Origin: f.ID, Name: f.rel, Mime: f.Mime, Fingerprint: f.fingerprint(), IndexedAt: now}
	if at, err := time.Parse(time.RFC3339, f.Modified); err == nil {
		d.OriginTime = at.UTC()
	}
	fail := func(detail string, retry bool) (document, string) {
		d.State, d.Detail, d.Retry = stateFailed, detail, retry
		return d, ""
	}
	j := judge(f, document{}, false)
	switch {
	case j.Pending:
		d.State, d.Detail = statePending, "그림 파일이다. OCR이 필요하다"
		return d, ""
	case !j.Verbatim && !j.Extract:
		d.State, d.Detail = stateUnsupported, "변환기가 없는 형식이다"
		return d, ""
	}
	tmp, size, err := drv.fetch(ctx, f, s.tmp)
	if err != nil {
		return fail(reason(err), errors.Is(err, errTransient))
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	var body string
	if j.Verbatim {
		if _, err = tmp.Seek(0, io.SeekStart); err == nil {
			body, err = verbatim(tmp)
		}
	} else {
		body, err = extract(ctx, tmp, size, f.Name+exportAs[f.Mime].ext)
	}
	if err != nil {
		return fail(err.Error(), false)
	}
	switch outcome(f, countChars(body)) {
	case statePending:
		d.State, d.Detail = statePending, "PDF에 글자가 없다(스캔본). OCR이 필요하다"
	case stateEmpty:
		d.State, d.Detail = stateEmpty, "변환했으나 글자가 없다"
	default:
		d.State, d.Path = stateReady, want
	}
	return d, body
}
