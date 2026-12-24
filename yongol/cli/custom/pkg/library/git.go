package library

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/go-git/go-billy/v5/osfs"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const (
	// Markdown 하나의 최대 크기.
	maxMarkdown = 16 << 20

	branch = plumbing.ReferenceName("refs/heads/main")
	// origin이 갖고 있다고 확인한 끝. 여기부터 branch까지가 아직 보내지 못한 커밋이다.
	synced = plumbing.ReferenceName("refs/mdman/origin")
	// 받아 오기가 쓰는 자리. 시간을 넘겨 버려둔 받아 오기가 synced를 건드리지 않게 따로 둔다.
	fetched = plumbing.ReferenceName("refs/mdman/fetched")
)

var (
	errOccupied = errors.New("그 자리에 폴더나 다른 문서가 있다")
	errDiverged = errors.New("origin의 끝이 이 저장소와 이어지지 않는다")
	errNoOrigin = errors.New("Git 원격의 자격이 없다(Secret mdman-git의 url, ssh-privatekey, known_hosts)")
)

// vault는 MDMan 혼자 쓰는 bare 저장소다. 작업 폴더를 두지 않으므로 커밋이 곧 문서의 상태이고,
// 쓰다 만 파일이나 링크를 따라갈 일이 없다. 쓰기는 Library가 하나씩 줄 세운다.
type vault struct {
	dir    string
	tip    atomic.Pointer[plumbing.Hash]
	origin plumbing.Hash
	// origin이 받은 이력에서 닿는다고 이미 확인한 객체. sweep이 옛 이력을 다시 훑지 않게 한다.
	known map[plumbing.Hash]struct{}
}

// open은 저장소를 새로 연다. go-git의 저장소는 여러 고루틴이 함께 쓸 수 없어 일마다 따로 연다.
func (v *vault) open() *filesystem.Storage {
	return filesystem.NewStorage(osfs.New(v.dir), cache.NewObjectLRU(16*cache.MiByte))
}

func (v *vault) head() plumbing.Hash { return *v.tip.Load() }

// openVault는 저장소를 연다. 없으면 만들고, 끝 커밋을 읽을 수 없게 깨졌으면 옆으로 치워 두고 새로 만든다.
// 새로 만든 저장소는 origin에서 다시 받아 온다.
func openVault(dir string, now time.Time) (*vault, error) {
	v := &vault{dir: dir, known: map[plumbing.Hash]struct{}{}}
	if err := tidy(dir); err != nil {
		return nil, err
	}
	load := func() error {
		if _, err := git.PlainOpen(dir); err != nil {
			return err
		}
		st, tips := v.open(), [2]plumbing.Hash{}
		for i, name := range []plumbing.ReferenceName{branch, synced} {
			ref, err := st.Reference(name)
			if err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
				return err
			}
			if err != nil {
				continue
			}
			tips[i] = ref.Hash()
			files, err := listing(st, tips[i], "")
			if err != nil {
				return err
			}
			for _, f := range files {
				if err := st.HasEncodedObject(f.blob); err != nil {
					return err
				}
			}
		}
		v.tip.Store(&tips[0])
		v.origin = tips[1]
		return nil
	}
	err := load()
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, git.ErrRepositoryNotExists) {
		aside := dir + ".broken-" + strconv.FormatInt(now.UnixNano(), 10)
		if err := os.Rename(dir, aside); err != nil {
			return nil, err
		}
		log.Printf("Git 저장소가 깨져 %s로 옮기고 새로 만든다. origin에 없는 문서가 남아 있을 수 있어 지우지 않는다", filepath.Base(aside))
	}
	if _, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{InitOptions: git.InitOptions{DefaultBranch: branch}, Bare: true}); err != nil {
		return nil, err
	}
	return v, load()
}

// tidy는 객체를 쓰거나 받아 오다 죽어 남은 임시 파일을 지운다. 문서의 원문이 들어 있을 수 있다. 아무도 저장소를 쓰지 않을 때 불러야 한다.
func tidy(dir string) error {
	packs := filepath.Join(dir, "objects", "pack")
	left, err := filepath.Glob(filepath.Join(packs, "tmp_*"))
	if err != nil {
		return err
	}
	// 묶음보다 목차를 먼저 쓴다. 쓰다 만 목차가 남으면 같은 묶음을 다시 받아도 고쳐 쓰지 않아 저장소가 깨진 것이 된다.
	lists, err := filepath.Glob(filepath.Join(packs, "pack-*.idx"))
	if err != nil {
		return err
	}
	for _, name := range lists {
		if _, err := os.Lstat(strings.TrimSuffix(name, ".idx") + ".pack"); errors.Is(err, os.ErrNotExist) {
			left = append(left, name)
		}
	}
	return discard(left)
}

func discard(names []string) error {
	for _, name := range names {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// point는 ref를 옮긴다. 옮기다 죽어도 빈 파일이 남지 않게 다른 이름으로 쓴 뒤 바꾼다.
func (v *vault) point(name plumbing.ReferenceName, to plumbing.Hash) error {
	full := filepath.Join(v.dir, filepath.FromSlash(name.String()))
	if to.IsZero() {
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return err
	}
	next := filepath.Join(v.dir, "mdman-next")
	if err := os.WriteFile(next, []byte(to.String()+"\n"), 0o640); err != nil {
		return err
	}
	return os.Rename(next, full)
}

func (v *vault) setHead(to plumbing.Hash) error {
	if err := v.point(branch, to); err != nil {
		return err
	}
	v.tip.Store(&to)
	return nil
}

func (v *vault) setOrigin(to plumbing.Hash) error {
	if to == v.origin {
		return nil
	}
	if err := v.point(synced, to); err != nil {
		return err
	}
	// origin이 뒤로 갔거나 딴 이력이 됐으면 기억한 객체가 더는 origin에 없을 수 있다. 나중에 거절되면 치워야 한다.
	if _, err := after(v.open(), v.origin, to); err != nil {
		clear(v.known)
	}
	v.origin = to
	return nil
}

// sweep은 어느 가지에서도 닿지 않는 객체를 지운다. 물린 문서의 원문을 저장소에 남기지 않으려는 것이다.
// 쓰다 만 객체의 임시 파일도 지운다. 받아 온 묶음(pack)은 origin에 있던 것이라 건드리지 않는다.
// 아직 가지에 달지 않은 객체가 없을 때 불러야 한다.
func (v *vault) sweep() error {
	st := v.open()
	// 끝까지 훑은 뒤에만 기억한다. 훑다 만 것을 기억하면 다음에 닿는 객체를 지울 수 있다.
	sent, live := map[plumbing.Hash]struct{}{}, map[plumbing.Hash]struct{}{}
	if err := v.reach(st, v.origin, sent); err != nil {
		return err
	}
	maps.Copy(v.known, sent)
	refs, err := st.IterReferences()
	if err != nil {
		return err
	}
	if err := refs.ForEach(func(r *plumbing.Reference) error {
		if r.Type() != plumbing.HashReference {
			return nil
		}
		return v.reach(st, r.Hash(), live)
	}); err != nil {
		return err
	}
	if err := st.ForEachObjectHash(func(h plumbing.Hash) error {
		_, old := v.known[h]
		if _, now := live[h]; old || now {
			return nil
		}
		return st.DeleteLooseObject(h)
	}); err != nil {
		return err
	}
	left, err := filepath.Glob(filepath.Join(v.dir, "objects", "pack", "tmp_obj_*"))
	if err != nil {
		return err
	}
	return discard(left)
}

// reach는 커밋에서 닿는 객체를 seen에 모은다. 이미 아는 객체 아래로는 내려가지 않는다.
func (v *vault) reach(st storage.Storer, from plumbing.Hash, seen map[plumbing.Hash]struct{}) error {
	for todo := []plumbing.Hash{from}; len(todo) > 0; {
		h := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		_, old := v.known[h]
		if _, now := seen[h]; old || now || h.IsZero() {
			continue
		}
		seen[h] = struct{}{}
		o, err := object.GetObject(st, h)
		if err != nil {
			return err
		}
		switch o := o.(type) {
		case *object.Commit:
			todo = append(append(todo, o.ParentHashes...), o.TreeHash)
		case *object.Tree:
			for _, e := range o.Entries {
				switch e.Mode {
				case filemode.Dir:
					todo = append(todo, e.Hash)
				case filemode.Submodule: // 다른 저장소의 커밋이라 여기에 없다
				default:
					seen[e.Hash] = struct{}{}
				}
			}
		}
	}
	return nil
}

// edit는 문서 하나의 변경이다. blob이 비면 지운다.
type edit struct {
	path string
	blob plumbing.Hash
}

func treeOf(st storage.Storer, commit plumbing.Hash) (*object.Tree, error) {
	if commit.IsZero() {
		return &object.Tree{}, nil
	}
	c, err := object.GetCommit(st, commit)
	if err != nil {
		return nil, err
	}
	return object.GetTree(st, c.TreeHash)
}

// listing은 한 커밋에 있는 문서를 경로 순으로 돌려준다. 보통 파일인 .md만 문서로 본다.
func listing(st storage.Storer, commit plumbing.Hash, prefix string) ([]edit, error) {
	root, err := treeOf(st, commit)
	if err != nil {
		return nil, err
	}
	var out []edit
	var walk func(t *object.Tree, at string) error
	walk = func(t *object.Tree, at string) error {
		for _, e := range t.Entries {
			p := at + e.Name
			switch {
			case e.Mode == filemode.Dir:
				dir := p + "/"
				if !strings.HasPrefix(dir, prefix) && !strings.HasPrefix(prefix, dir) {
					continue
				}
				sub, err := object.GetTree(st, e.Hash)
				if err != nil {
					return err
				}
				if err := walk(sub, dir); err != nil {
					return err
				}
			case regular(e.Mode) && strings.HasSuffix(p, ".md") && strings.HasPrefix(p, prefix):
				out = append(out, edit{p, e.Hash})
			}
		}
		return nil
	}
	if err := walk(root, ""); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

func regular(m filemode.FileMode) bool { return m == filemode.Regular || m == filemode.Executable }

// find는 한 커밋에서 문서의 blob을 찾는다. 문서가 아니거나 없으면 빈 해시다.
func find(st storage.Storer, commit plumbing.Hash, p string) (plumbing.Hash, error) {
	t, err := treeOf(st, commit)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if e, err := t.FindEntry(p); err == nil && regular(e.Mode) && strings.HasSuffix(p, ".md") {
		return e.Hash, nil
	}
	return plumbing.ZeroHash, nil
}

// spot은 그 경로에 문서를 둘 때 부딪히는 것이 있는지 본다.
func spot(st storage.Storer, commit plumbing.Hash, p string) (link, taken bool, err error) {
	t, err := treeOf(st, commit)
	if err != nil {
		return false, false, err
	}
	parts := strings.Split(p, "/")
	for i := range parts {
		e, err := t.FindEntry(strings.Join(parts[:i+1], "/"))
		if err != nil {
			return false, false, nil
		}
		last := i == len(parts)-1
		switch {
		case e.Mode == filemode.Dir:
			taken = last
		case regular(e.Mode):
			taken = !last
		default:
			link = true
		}
		if link || taken {
			break
		}
	}
	return link, taken, nil
}

func blobText(st storage.Storer, h plumbing.Hash) ([]byte, error) {
	b, err := object.GetBlob(st, h)
	if err != nil {
		return nil, err
	}
	r, err := b.Reader()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func writeBlob(st storage.Storer, text []byte) (plumbing.Hash, error) {
	o := st.NewEncodedObject()
	o.SetType(plumbing.BlobObject)
	w, err := o.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if _, err := w.Write(text); err != nil {
		return plumbing.ZeroHash, err
	}
	if err := w.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	return st.SetEncodedObject(o)
}

// graft는 트리에 변경 하나를 얹은 새 트리를 쓴다. 비게 된 폴더는 없앤다. 빈 해시는 빈 트리다.
func graft(st storage.Storer, tree plumbing.Hash, parts []string, blob plumbing.Hash) (plumbing.Hash, error) {
	var entries []object.TreeEntry
	if !tree.IsZero() {
		t, err := object.GetTree(st, tree)
		if err != nil {
			return tree, err
		}
		entries = t.Entries
	}
	var old object.TreeEntry
	next := make([]object.TreeEntry, 0, len(entries)+1)
	for _, e := range entries {
		if e.Name == parts[0] {
			old = e
			continue
		}
		next = append(next, e)
	}
	add := object.TreeEntry{Name: parts[0], Mode: filemode.Regular, Hash: blob}
	if len(parts) == 1 {
		if old.Mode == filemode.Dir {
			if blob.IsZero() {
				return tree, nil
			}
			return tree, errOccupied
		}
	} else {
		if old.Name != "" && old.Mode != filemode.Dir {
			if blob.IsZero() {
				return tree, nil
			}
			return tree, errOccupied
		}
		sub, err := graft(st, old.Hash, parts[1:], blob)
		if err != nil {
			return tree, err
		}
		add.Mode, add.Hash = filemode.Dir, sub
	}
	if !add.Hash.IsZero() {
		next = append(next, add)
	}
	if len(next) == 0 {
		return plumbing.ZeroHash, nil
	}
	sort.Sort(object.TreeEntrySorter(next))
	return writeObject(st, &object.Tree{Entries: next})
}

func writeObject(st storage.Storer, x interface {
	Encode(plumbing.EncodedObject) error
}) (plumbing.Hash, error) {
	o := st.NewEncodedObject()
	if err := x.Encode(o); err != nil {
		return plumbing.ZeroHash, err
	}
	return st.SetEncodedObject(o)
}

// commit은 parent 위에 변경을 얹은 커밋을 만든다. 달라지는 것이 없으면 parent를 그대로 돌려준다. 가지는 옮기지 않는다.
func commit(st storage.Storer, parent plumbing.Hash, edits []edit, message string, when time.Time) (plumbing.Hash, error) {
	var before plumbing.Hash
	if !parent.IsZero() {
		c, err := object.GetCommit(st, parent)
		if err != nil {
			return parent, err
		}
		before = c.TreeHash
	}
	tree := before
	for _, e := range edits {
		var err error
		if tree, err = graft(st, tree, strings.Split(e.path, "/"), e.blob); err != nil {
			return parent, err
		}
	}
	if tree == before {
		return parent, nil
	}
	if tree.IsZero() {
		var err error
		if tree, err = writeObject(st, &object.Tree{}); err != nil {
			return parent, err
		}
		if tree == before {
			return parent, nil
		}
	}
	who := object.Signature{Name: "MDMan", Email: "mdman@localhost", When: when.UTC()}
	c := &object.Commit{Author: who, Committer: who, Message: message, TreeHash: tree}
	if !parent.IsZero() {
		c.ParentHashes = []plumbing.Hash{parent}
	}
	return writeObject(st, c)
}

// changes는 커밋 하나가 첫 부모에서 바꾼 문서다.
func changes(st storage.Storer, h plumbing.Hash) (*object.Commit, []edit, error) {
	c, err := object.GetCommit(st, h)
	if err != nil {
		return nil, nil, err
	}
	var before plumbing.Hash
	if len(c.ParentHashes) > 0 {
		before = c.ParentHashes[0]
	}
	a, err := treeOf(st, before)
	if err != nil {
		return nil, nil, err
	}
	b, err := treeOf(st, h)
	if err != nil {
		return nil, nil, err
	}
	diff, err := object.DiffTree(a, b)
	if err != nil {
		return nil, nil, err
	}
	var gone, put []edit
	for _, d := range diff {
		if d.To.Name != "" {
			put = append(put, edit{d.To.Name, d.To.TreeEntry.Hash})
		} else {
			gone = append(gone, edit{path: d.From.Name})
		}
	}
	return c, append(gone, put...), nil
}

// after는 from 다음부터 to까지의 커밋을 오래된 순으로 돌려준다. from에서 이어지지 않으면 errDiverged다.
func after(st storage.Storer, from, to plumbing.Hash) ([]plumbing.Hash, error) {
	var out []plumbing.Hash
	for at := to; at != from; {
		if at.IsZero() {
			return nil, errDiverged
		}
		out = append(out, at)
		c, err := object.GetCommit(st, at)
		if err != nil {
			return nil, err
		}
		at = plumbing.ZeroHash
		if len(c.ParentHashes) > 0 {
			at = c.ParentHashes[0]
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// replay는 커밋들의 변경을 base 위에 차례로 다시 얹는다. 내용이 이미 같은 문서는 다시 쓰지 않는다.
// 폴더와 문서의 자리가 겹쳐 얹을 수 없는 커밋은 빼고 까닭과 함께 돌려준다.
func replay(st storage.Storer, commits []plumbing.Hash, base plumbing.Hash) (plumbing.Hash, []refused, error) {
	var out []refused
	for _, h := range commits {
		c, edits, err := changes(st, h)
		if err != nil {
			return base, nil, err
		}
		var keep []edit
		for _, e := range edits {
			if !e.blob.IsZero() {
				have, err := find(st, base, e.path)
				if err != nil {
					return base, nil, err
				}
				if same, err := sameContent(st, have, e.blob); err != nil {
					return base, nil, err
				} else if same {
					continue
				}
			}
			keep = append(keep, e)
		}
		next, err := commit(st, base, keep, c.Message, c.Committer.When)
		if errors.Is(err, errOccupied) {
			out = append(out, refused{edits, err.Error()})
			continue
		}
		if err != nil {
			return base, nil, err
		}
		base = next
	}
	return base, out, nil
}

// sameContent는 MDMan이 쓴 항목을 빼고 견준다. 출처가 다르면 다른 문서로 본다.
func sameContent(st storage.Storer, a, b plumbing.Hash) (bool, error) {
	if a == b || a.IsZero() || b.IsZero() {
		return a == b, nil
	}
	x, err := blobText(st, a)
	if err != nil {
		return false, err
	}
	y, err := blobText(st, b)
	if err != nil {
		return false, err
	}
	mx, rx := split(string(x))
	my, ry := split(string(y))
	return rx == ry && mx.Source == my.Source, nil
}

// remote는 자격을 갖춘 origin이다. 자격은 쓸 때마다 Secret에서 읽고 저장소 설정에 남기지 않는다.
type remote struct {
	url  string
	keys *gitssh.PublicKeys
}

// keyed는 접속 시간 상한을 더한 SSH 공개 키 인증이다.
type keyed struct{ *gitssh.PublicKeys }

func (k keyed) ClientConfig() (*ssh.ClientConfig, error) {
	c, err := k.PublicKeys.ClientConfig()
	if err == nil {
		c.Timeout = 15 * time.Second
	}
	return c, err
}

// readRemote는 PushMan이 받는 길인 SSH만 받는다. 호스트 키를 확인할 수 없으면 접속하지 않는다.
func readRemote(dir string) (*remote, error) {
	url, key := secretValue(dir, "url"), secretValue(dir, "ssh-privatekey")
	if url == "" || key == "" || secretValue(dir, "known_hosts") == "" {
		return nil, errNoOrigin
	}
	at, err := transport.NewEndpoint(url)
	if err != nil || at.Protocol != "ssh" {
		return nil, errors.New("Git 원격의 url이 SSH 주소가 아니다(Secret mdman-git의 url)")
	}
	user, port := at.User, at.Port
	if user == "" {
		user = "git"
	}
	if port <= 0 {
		port = gitssh.DefaultPort
	}
	keys, err := gitssh.NewPublicKeys(user, []byte(key+"\n"), "")
	if err != nil {
		return nil, errors.New("Git 원격의 개인 키를 읽지 못했다(Secret mdman-git의 ssh-privatekey)")
	}
	hosts, err := gitssh.NewKnownHostsDb(filepath.Join(dir, "known_hosts"))
	if err != nil {
		return nil, errors.New("Git 원격의 호스트 키 목록을 읽지 못했다(Secret mdman-git의 known_hosts)")
	}
	keys.HostKeyCallback = hosts.HostKeyCallback()
	keys.HostKeyAlgorithms = hosts.HostKeyAlgorithms(net.JoinHostPort(at.Host, strconv.Itoa(port)))
	return &remote{url, keys}, nil
}

// patience는 원격이 호스트 키를 내보일 때까지 기다리는 시간이다. 접속만 받고 답하지 않는 원격을 일찍 가려낸다.
var patience = 20 * time.Second

// greeted는 이번 접속에 쓸 자격과, 원격이 호스트 키를 내보이면 닫히는 통로다.
func (r *remote) greeted() (transport.AuthMethod, <-chan struct{}) {
	met, once := make(chan struct{}), new(sync.Once)
	keys := *r.keys
	check := keys.HostKeyCallback
	keys.HostKeyCallback = func(host string, at net.Addr, key ssh.PublicKey) error {
		once.Do(func() { close(met) })
		return check(host, at, key)
	}
	return keyed{&keys}, met
}

func (r *remote) on(st storage.Storer) *git.Remote {
	return git.NewRemote(st, &config.RemoteConfig{Name: "origin", URLs: []string{r.url}})
}

// within은 f를 시간 안에 끝낸다. go-git의 SSH는 악수하는 동안 ctx를 보지 않으므로, 넘기면 기다리지 않고 돌아온다.
func within(ctx context.Context, limit time.Duration, met <-chan struct{}, f func(context.Context) error) error {
	c, cancel := context.WithTimeout(ctx, limit)
	silent := time.NewTimer(patience)
	defer silent.Stop()
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- f(c)
	}()
	for {
		select {
		case err := <-done:
			return err
		case <-silent.C:
			select {
			case <-met:
			default:
				cancel()
				return context.DeadlineExceeded
			}
		case <-c.Done():
			select {
			case err := <-done:
				return err
			default:
				return c.Err()
			}
		}
	}
}

// spoken은 원격이 푸시하는 동안 한 말의 앞부분을 모은다. 버려둔 푸시가 나중에 쓸 수도 있어 잠근다.
type spoken struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *spoken) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Write(p[:min(len(p), max(0, 4096-s.b.Len()))])
	return len(p), nil
}

func (s *spoken) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := strings.Map(func(r rune) rune {
		if r == '\r' {
			return '\n'
		}
		if unicode.IsControl(r) && r != '\n' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s.b.String(), ""))
	return strings.TrimSpace(text)
}

// declined는 origin의 훅이 내용 때문에 받지 않았다는 뜻이다.
type declined struct{ reason string }

func (d *declined) Error() string { return d.reason }

// recent는 origin의 끝보다 앞선 커밋을 없는 것처럼 보이는 저장소다. go-git은 보낼 것을 고르려고 origin이 가진 이력을 모두 읽는데,
// 끝 커밋의 것만 빼도 보낼 것이 빠지지 않는다. 옛 판과 같은 내용으로 되돌린 문서를 한 번 더 보낼 뿐이다.
type recent struct {
	*filesystem.Storage
	before []plumbing.Hash
}

func (r recent) EncodedObject(kind plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	if slices.Contains(r.before, h) {
		return nil, plumbing.ErrObjectNotFound
	}
	return r.Storage.EncodedObject(kind, h)
}

func (v *vault) recent() recent {
	st := recent{Storage: v.open()}
	if c, err := object.GetCommit(st.Storage, v.origin); err == nil {
		st.before = c.ParentHashes
	}
	return st
}

// push는 커밋 하나까지를 origin의 가지에 올린다. 강제로 덮어쓰지 않는다.
func (v *vault) push(ctx context.Context, r *remote, tip plumbing.Hash, limit time.Duration) error {
	said := &spoken{}
	auth, met := r.greeted()
	short := v.recent()
	err := within(ctx, limit, met, func(c context.Context) error {
		send := func(st storage.Storer) error {
			return r.on(st).PushContext(c, &git.PushOptions{RemoteName: "origin", Auth: auth, Progress: said,
				RefSpecs: []config.RefSpec{config.RefSpec(tip.String() + ":" + branch.String())}})
		}
		err := send(short)
		// origin의 끝이 알던 곳이 아니면 옛 이력까지 보아야 이어지는지 안다.
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			err = send(v.open())
		}
		return err
	})
	switch {
	case err == nil, errors.Is(err, git.NoErrAlreadyUpToDate):
		return nil
	case strings.Contains(err.Error(), "non-fast-forward"):
		return errDiverged
	case strings.Contains(err.Error(), "hook declined"):
		text := said.text()
		// PushMan은 기록할 곳에 닿지 못하거나 다 검사하지 못했을 때도 훅에서 거절한다. 문서 탓이 아니므로 물리지 않고 다시 보낸다.
		if strings.Contains(text, "PushMan:") && !strings.Contains(text, "비밀로 보이는 값") {
			return errors.New("PushMan이 지금은 받지 못한다: " + text)
		}
		if text == "" {
			text = "origin의 훅이 거절했다"
		}
		return &declined{text}
	}
	return errors.New(gitReason(err))
}

// fetch는 origin 가지의 끝을 받아 온다. 가지가 아직 없으면 빈 해시다.
func (v *vault) fetch(ctx context.Context, r *remote, limit time.Duration) (plumbing.Hash, error) {
	auth, met := r.greeted()
	err := within(ctx, limit, met, func(c context.Context) error {
		return r.on(v.open()).FetchContext(c, &git.FetchOptions{RemoteName: "origin", Auth: auth, Tags: git.NoTags, Force: true,
			RefSpecs: []config.RefSpec{config.RefSpec("+" + branch.String() + ":" + fetched.String())}})
	})
	switch {
	case errors.Is(err, transport.ErrEmptyRemoteRepository), errors.Is(err, git.NoMatchingRefSpecError{}):
		return plumbing.ZeroHash, nil
	case err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate):
		return plumbing.ZeroHash, errors.New(gitReason(err))
	}
	ref, err := v.open().Reference(fetched)
	if err != nil {
		return plumbing.ZeroHash, errors.New("origin의 끝 커밋을 받지 못했다")
	}
	return ref.Hash(), nil
}

// attach는 받아 온 origin의 끝에 이 저장소를 이으려면 끝이 어디여야 하는지와, 얹지 못해 빠지는 커밋을 정한다. 가지는 옮기지 않는다.
// 디스크를 잃은 뒤에는 origin이 앞서 있다. 그사이 새로 받은 문서가 있으면 origin 위에 다시 얹는다.
func (v *vault) attach(tip plumbing.Hash) (plumbing.Hash, []refused, error) {
	st, head := v.open(), v.head()
	if tip.IsZero() {
		return head, nil, nil
	}
	if _, err := after(st, tip, head); err == nil || !errors.Is(err, errDiverged) {
		return head, nil, err
	}
	if _, err := after(st, head, tip); err == nil || !errors.Is(err, errDiverged) {
		return tip, nil, err
	}
	// 한 번이라도 이어졌던 origin이 딴 이력이 됐으면 문서를 잃을 수 있으므로 손대지 않는다.
	if !v.origin.IsZero() {
		if _, err := after(st, v.origin, tip); err != nil {
			return head, nil, err
		}
	}
	unsent, err := after(st, v.origin, head)
	if err != nil {
		return head, nil, err
	}
	return replay(st, unsent, tip)
}

// refused는 origin이 받지 않거나 자리가 겹쳐 물린 커밋이다.
type refused struct {
	edits  []edit
	reason string
}

// step은 보내지 못한 커밋 하나다.
type step struct {
	hash  plumbing.Hash
	edits []edit
}

// 한 번의 push에 싣는 크기. go-git은 보낼 것을 메모리에 펼치므로 끊어서 보낸다. 커밋 하나가 이보다 크면 그것만 보낸다.
const pushBytes = 8 << 20

// batch는 from 다음부터 to까지에서 한 번에 보낼 앞부분을 고른다. most가 0보다 크면 커밋 수도 그만큼까지다.
func batch(st storage.Storer, from, to plumbing.Hash, most int) ([]step, error) {
	unsent, err := after(st, from, to)
	if err != nil {
		return nil, err
	}
	var out []step
	size := int64(0)
	for _, h := range unsent {
		if most > 0 && len(out) == most {
			break
		}
		c, edits, err := changes(st, h)
		if err != nil {
			return nil, err
		}
		n, err := weigh(st, c.TreeHash, edits)
		if err != nil {
			return nil, err
		}
		if size += n; len(out) > 0 && size > pushBytes {
			break
		}
		out = append(out, step{h, edits})
	}
	return out, nil
}

// weigh는 커밋 하나가 새로 쓴 본문과 폴더 목록의 크기다. 큰 폴더에 작은 문서를 하나씩 더할 때는 폴더 목록이 본문보다 크다.
func weigh(st storage.Storer, root plumbing.Hash, edits []edit) (int64, error) {
	size, err := st.EncodedObjectSize(root)
	if err != nil {
		return 0, err
	}
	t, err := object.GetTree(st, root)
	if err != nil {
		return 0, err
	}
	for _, e := range edits {
		objects := []plumbing.Hash{}
		if !e.blob.IsZero() {
			objects = append(objects, e.blob)
		}
		for i, r := range e.path {
			if r != '/' {
				continue
			}
			if dir, err := t.FindEntry(e.path[:i]); err == nil {
				objects = append(objects, dir.Hash)
			}
		}
		for _, h := range objects {
			n, err := st.EncodedObjectSize(h)
			if err != nil {
				return 0, err
			}
			size += n
		}
	}
	return size, nil
}

// gitReason은 원격 오류를 주소와 자격 값이 들어가지 않는 문장으로 바꾼다.
func gitReason(err error) string {
	var host *knownhosts.KeyError
	switch {
	case errors.As(err, &host):
		return "Git 원격의 호스트 키가 known_hosts와 다르다(Secret mdman-git의 known_hosts)"
	case strings.Contains(err.Error(), "unable to authenticate"), errors.Is(err, transport.ErrAuthenticationRequired), errors.Is(err, transport.ErrAuthorizationFailed):
		return "Git 원격이 자격을 받지 않았다(Secret mdman-git의 ssh-privatekey)"
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return "Git 원격에 그 저장소가 없다(Secret mdman-git의 url)"
	case errors.Is(err, context.DeadlineExceeded):
		return "Git 원격이 시간 안에 답하지 않았다"
	}
	return "Git 원격에 닿지 못했다"
}
