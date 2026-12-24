package library

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Git의 이름과 그 변형, 비슷하지만 괜찮은 이름. 어느 쪽인지는 git fsck가 정한다.
var nearGit = func() []string {
	out := []string{".gitignore", ".mailmap", ".gitignore.", "gitign~1", "gi250a~1", "mailma~1", ".github", ".gitkeep", ".gitmodule", ".gitmodules2",
		".gitmodules-설명", ".gitmodules .md", "gitmodules", "a.gitmodules", "_.gitmodules", "git", "git~2", "git~1a", ".gitt", ".git-설명", "gitmod~5", "gitmod~0",
		"gitmod~12", "gitatt~5", "gi7eba~0", "gi7ebb~1", "gi7eba~12", "gi7e~1", "g~1", "~1", "~1a00000", "~0100000", "gi7d2~123", ".gitattributeſ", ".g\u200bitmodules", "문서"}
	for _, name := range []string{".git", ".gitmodules", ".gitattributes"} {
		upper := strings.ToUpper(name)
		out = append(out, name, upper, name+".", name+" ", name+" . .", name+":x", name+" :", name+"::$INDEX_ALLOCATION", name+"x", name+". x", "."+name,
			"\u200c"+name, name+"\u200d", upper[:3]+"\u206a\ufeff"+upper[3:], name[:2]+"\u202e"+name[2:]+"\u200e.")
	}
	for _, name := range []string{"git~1", "gitmod~1", "gitmod~4", "gitatt~1", "gitatt~4", "gi7eba~1", "gi7eba~9", "gi7eb~10", "gi7e~100", "gi7~1000", "gi~10000", "g~100000",
		"~1000000", "gi7d29~1", "gi7d2~99", "gi7d~999"} {
		out = append(out, name, strings.ToUpper(name), name+" .", name+":s", name+"x")
	}
	return out
}()

// 막는 이름이 git fsck --strict가 오류로 보는 이름과 정확히 같아야 한다.
func TestReservedNamesMatchGit(t *testing.T) {
	v := newLibrary(t, newMemory(), Config{}).vault
	st := v.open()
	from := map[string]string{}
	for i, name := range nearGit {
		blob, err := writeBlob(st, fmt.Appendf(nil, "글 %d\n", i))
		if err != nil {
			t.Fatal(err)
		}
		sub, err := writeObject(st, &object.Tree{Entries: []object.TreeEntry{{Name: "x.md", Mode: filemode.Regular, Hash: blob}}})
		if err != nil {
			t.Fatal(err)
		}
		root, err := writeObject(st, &object.Tree{Entries: []object.TreeEntry{{Name: name, Mode: filemode.Dir, Hash: sub}}})
		if err != nil {
			t.Fatal(err)
		}
		from[sub.String()], from[root.String()] = name, name
	}
	// 오류가 있으면 0이 아닌 코드로 끝난다.
	out, _ := exec.Command("git", "-C", v.dir, "fsck", "--strict", "--no-dangling").CombinedOutput()
	refused := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "error") {
			continue
		}
		for hash, name := range from {
			if strings.Contains(line, hash) {
				refused[name] = true
			}
		}
	}
	if len(refused) < 60 || len(refused) == len(nearGit) {
		t.Fatalf("fsck가 %d개를 거절했다:\n%s", len(refused), out)
	}
	for _, name := range nearGit {
		if got := gitReserved("a/" + name + "/x.md"); got != refused[name] {
			t.Errorf("%q: 막음 %v, git fsck %v", name, got, refused[name])
		}
		clean := cleanName(name)
		if gitReserved(clean) || !refused[strings.TrimSpace(name)] && clean != strings.TrimSpace(name) {
			t.Errorf("%q를 %q로 고쳤다", name, clean)
		}
	}
}

func TestReservedNamesAreRefused(t *testing.T) {
	ctx := context.Background()
	l := newLibrary(t, newMemory(), Config{})
	for _, p := range []string{".gitmodules/x.md", "a/.GitModules/x.md", ".gitattributes /x.md", "gitmod~1/x.md", ".gitmodules:x.md", ".gitattri\u200dbutes/x.md"} {
		if _, err := l.Put(ctx, "s", p, "글\n"); refusal(err) != CodeInvalid {
			t.Errorf("%q를 받았다: %v", p, err)
		}
	}
	for _, p := range []string{".gitignore/x.md", ".mailmap/x.md", ".gitmodules.md", ".gitattributes 설명.md"} {
		put(t, l, p, "글\n")
	}
	run(t, l.vault.dir, "fsck", "--strict")
}

// 막기 전에 보관한 경로가 있어도 다시 뜨고, 읽고, 푸시하고, 거절된 것을 물리고, 드라이브의 것은 새 이름으로 옮긴다.
func TestStoredReservedNames(t *testing.T) {
	eachIndex(t, func(t *testing.T, ix index) {
		ctx := context.Background()
		o, fake := newOrigin(t), newFakeDrive(t)
		fake.set("folder", fakeFile{name: ".gitattributes", mime: mimeFolder})
		fake.set("id", fakeFile{name: "a.txt", parent: "folder", body: []byte("변환본")})
		cfg := Config{Data: t.TempDir(), DriveDir: driveSecrets(t, fake)}
		l := newLibrary(t, ix, cfg)
		l.cycle(ctx)
		st := l.vault.open()
		mine, err := writeBlob(st, []byte("옛 문서\n"))
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := find(st, l.vault.head(), "drive/_.gitattributes/a.txt.md")
		if err != nil || theirs.IsZero() {
			t.Fatal("드라이브의 이름을 고치지 않았다", err)
		}
		if err := l.commit([]edit{{path: "drive/_.gitattributes/a.txt.md"}, {"drive/.gitattributes/a.txt.md", theirs}, {".gitmodules/x.md", mine}}, "옛 경로"); err != nil {
			t.Fatal(err)
		}
		rows, _ := ix.bySource(ctx, sourceDrive)
		old := rows["id"]
		old.Name, old.Path = ".gitattributes/a.txt", "drive/.gitattributes/a.txt.md"
		if err := ix.put(ctx, old); err != nil {
			t.Fatal(err)
		}
		put(t, l, "bad.md", synthetic)
		put(t, l, "good.md", "가\n")

		cfg.GitDir = o.secrets
		l = newLibrary(t, ix, cfg)
		if !strings.HasSuffix(body(t, l, ".gitmodules/x.md"), "옛 문서\n") || !strings.HasSuffix(body(t, l, "drive/.gitattributes/a.txt.md"), "변환본\n") {
			t.Error("옛 경로를 읽지 못한다")
		}
		if got := o.files(t); got != ".gitmodules/x.md drive/.gitattributes/a.txt.md good.md" {
			t.Errorf("origin: %s", got)
		}
		fake.set("other", fakeFile{name: "b.txt", body: []byte("새 것")})
		l.cycle(ctx)
		if got := o.files(t); got != ".gitmodules/x.md drive/_.gitattributes/a.txt.md drive/b.txt.md good.md" {
			t.Errorf("origin: %s", got)
		}
		if l.litter || gitState(t, l).Status != statusOK {
			t.Errorf("상태 %+v", gitState(t, l))
		}
		// 디스크를 잃어도 origin에서 되살린다.
		l = newLibrary(t, ix, Config{GitDir: o.secrets})
		if missing(l, ".gitmodules/x.md") || l.vault.head() == plumbing.ZeroHash {
			t.Error("되살리지 못했다")
		}
	})
}
