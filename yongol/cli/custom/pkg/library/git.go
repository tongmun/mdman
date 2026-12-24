package library

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// Markdown 하나의 최대 크기. 넘으면 색인하지 않고 실패로 적는다.
const maxMarkdown = 16 << 20

// tally는 확인 한 번에서 바뀐 것을 센다.
type tally struct {
	Indexed, Converted, Pending, Unsupported, Empty, Failed, Removed int64
}

func (t tally) changed() bool { return t != tally{} }

func markdownName(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

// syncGit은 Git 원격의 기본 가지 끝에 있는 Markdown을 색인에 맞춘다.
// 원격의 끝이 지난번과 같으면 아무것도 하지 않는다.
func (s *server) syncGit(ctx context.Context) (tally, error) {
	var t tally
	now := time.Now().UTC()
	url := secretValue(s.gitDir, "url")
	if url == "" {
		return t, s.store.mark(ctx, sourceGit, statusNoCredentials, "Git 주소가 없다(Secret mdman-git의 url)", "", false, now)
	}
	var auth transport.AuthMethod
	if user, pass := secretValue(s.gitDir, "username"), secretValue(s.gitDir, "password"); user != "" || pass != "" {
		auth = &githttp.BasicAuth{Username: user, Password: pass}
	}
	fail := func(detail string) (tally, error) {
		return t, s.store.mark(ctx, sourceGit, statusError, detail, "", false, now)
	}

	dir := filepath.Join(s.data, "git")
	repo, err := git.PlainOpen(dir)
	if errors.Is(err, git.ErrRepositoryNotExists) {
		repo, err = git.PlainInit(dir, true)
	}
	if err != nil {
		return fail("저장소 사본을 열지 못했다")
	}
	// 주소는 확인할 때마다 Secret에서 읽으므로 저장소 사본의 설정에는 남기지 않는다.
	remote := git.NewRemote(repo.Storer, &config.RemoteConfig{Name: "origin", URLs: []string{url},
		Fetch: []config.RefSpec{"+refs/heads/*:refs/remotes/origin/*"}})

	c, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	refs, err := remote.ListContext(c, &git.ListOptions{Auth: auth})
	if errors.Is(err, transport.ErrEmptyRemoteRepository) {
		refs, err = nil, nil
	}
	if err != nil {
		return fail(gitReason(err))
	}
	head := remoteHead(refs)
	state, err := s.store.source(ctx, sourceGit)
	if err != nil {
		return t, err
	}
	cursor := url + "@" + head.String()
	if state.Cursor == cursor && state.Status == statusOK {
		return t, s.store.mark(ctx, sourceGit, statusOK, state.Detail, "", false, now)
	}

	want := map[string]*object.File{}
	var when time.Time
	if !head.IsZero() {
		err = remote.FetchContext(c, &git.FetchOptions{Auth: auth, Tags: git.NoTags, Force: true})
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return fail(gitReason(err))
		}
		commit, err := repo.CommitObject(head)
		if err != nil {
			return fail("원격의 끝 커밋을 받지 못했다")
		}
		when = commit.Committer.When.UTC()
		tree, err := commit.Tree()
		if err != nil {
			return fail("원격의 끝 커밋을 읽지 못했다")
		}
		err = tree.Files().ForEach(func(f *object.File) error {
			if (f.Mode == filemode.Regular || f.Mode == filemode.Executable) && markdownName(f.Name) && safePath(f.Name) {
				want[f.Name] = f
			}
			return nil
		})
		if err != nil {
			return fail("원격의 끝 커밋을 읽지 못했다")
		}
	}

	have, err := s.store.bySource(ctx, sourceGit)
	if err != nil {
		return t, err
	}
	for name, f := range want {
		old, known := have[name]
		if known && old.Fingerprint == f.Hash.String() {
			continue
		}
		d := document{Source: sourceGit, Origin: name, Name: name, Mime: "text/markdown", Fingerprint: f.Hash.String(),
			Revision: head.String(), OriginTime: when, IndexedAt: now, Bytes: f.Size}
		body, err := blob(f)
		if err == nil {
			d.State, d.Path = stateReady, sourceGit+"/"+name
			err = writeDoc(s.data, d.Path, body)
		}
		if err != nil {
			d.State, d.Path, d.Detail = stateFailed, "", "Markdown을 꺼내 두지 못했다"
			if errors.Is(err, errTooLarge) {
				d.Detail = "Markdown이 16MiB보다 크다"
			}
			if old.Path != "" {
				dropDoc(s.data, old.Path)
			}
			t.Failed++
		} else {
			t.Indexed++
		}
		if err := s.store.put(ctx, d); err != nil {
			return t, err
		}
	}
	for name, old := range have {
		if _, ok := want[name]; ok {
			continue
		}
		if err := s.store.remove(ctx, sourceGit, name); err != nil {
			return t, err
		}
		if old.Path != "" {
			dropDoc(s.data, old.Path)
		}
		t.Removed++
	}
	detail := "원격에 커밋이 없다"
	if !head.IsZero() {
		detail = "커밋 " + head.String()
	}
	return t, s.store.mark(ctx, sourceGit, statusOK, detail, cursor, true, now)
}

var errTooLarge = errors.New("too large")

func blob(f *object.File) ([]byte, error) {
	if f.Size > maxMarkdown {
		return nil, errTooLarge
	}
	r, err := f.Reader()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, maxMarkdown+1))
}

// remoteHead는 원격이 HEAD로 가리키는 가지의 끝을 찾는다. 가지가 없으면 빈 해시다.
func remoteHead(refs []*plumbing.Reference) plumbing.Hash {
	named := map[plumbing.ReferenceName]plumbing.Hash{}
	var target plumbing.ReferenceName
	for _, r := range refs {
		switch {
		case r.Name() == plumbing.HEAD && r.Type() == plumbing.SymbolicReference:
			target = r.Target()
		case r.Type() == plumbing.HashReference:
			named[r.Name()] = r.Hash()
		}
	}
	if h, ok := named[target]; ok {
		return h
	}
	return named[plumbing.HEAD]
}

// gitReason은 원격 오류를 주소와 자격 값이 들어가지 않는 문장으로 바꾼다.
func gitReason(err error) string {
	switch {
	case errors.Is(err, transport.ErrAuthenticationRequired), errors.Is(err, transport.ErrAuthorizationFailed):
		return "Git 원격이 자격을 받지 않았다(Secret mdman-git의 username, password)"
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return "Git 원격에 그 저장소가 없다(Secret mdman-git의 url)"
	case errors.Is(err, context.DeadlineExceeded):
		return "Git 원격이 5분 안에 답하지 않았다"
	}
	return "Git 원격에 닿지 못했다"
}
