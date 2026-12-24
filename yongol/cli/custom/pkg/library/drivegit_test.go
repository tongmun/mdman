package library

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestDriveInGit(t *testing.T) {
	eachIndex(t, func(t *testing.T, ix index) {
		ctx := context.Background()
		o, fake := newOrigin(t), newFakeDrive(t)
		drive := secretDir(t, map[string]string{"credentials.json": string(fake.credentials(t)), "folder_id": "root-folder", "api_url": fake.server.URL + "/drive/v3"})
		var told []string
		var counts map[string]int64
		cfg := Config{GitDir: o.secrets, DriveDir: drive, OnSync: func(outcome string, c map[string]int64) { told, counts = append(told, outcome), c }}
		l := newLibrary(t, ix, cfg)
		put(t, l, "mine.md", "낸 문서\n")
		fake.set("d-a", fakeFile{name: "가.txt", body: []byte("가의 내용")})
		fake.set("d-b", fakeFile{name: "나.md", body: []byte("---\ntitle: 나\n---\n나의 내용\n")})
		fake.set("d-bad", fakeFile{name: "비밀.txt", body: []byte("값 " + synthetic)})
		l.cycle(ctx)
		if got := o.files(t); got != "drive/가.txt.md drive/나.md mine.md" {
			t.Fatalf("origin의 문서: %s", got)
		}
		if want := map[string]int64{"converted": 3, "ocr_pending": 0, "unsupported": 0, "empty": 0, "failed": 0, "removed": 0}; !reflect.DeepEqual(told, []string{"success"}) || !reflect.DeepEqual(counts, want) {
			t.Fatalf("알림 %v %v", told, counts)
		}
		if got := body(t, l, "drive/나.md"); !strings.HasPrefix(got, "---\nmdman:\n  source: \"drive:d-b\"\n  time: ") || !strings.HasSuffix(got, "\ntitle: 나\n---\n나의 내용\n") {
			t.Fatalf("변환본의 꼴이 다르다:\n%s", got)
		}
		rows, _ := ix.bySource(ctx, sourceDrive)
		if d := rows["d-bad"]; d.State != stateFailed || d.Retry || !strings.Contains(d.Detail, "비밀로 보이는 값") {
			t.Fatalf("거절된 변환본의 기록: %+v", d)
		}

		// 바뀐 것이 없으면 알리지도, 거절된 것을 다시 보내지도 않는다.
		n := o.pushes.Load()
		l.cycle(ctx)
		if len(told) != 1 || o.pushes.Load() != n {
			t.Fatalf("바뀐 것이 없는데 알림 %d번, 푸시 %d번", len(told), o.pushes.Load()-n)
		}

		// 다시 받지 못하는 동안에는 옛 변환본을 보여 준다.
		fake.set("d-a", fakeFile{name: "가.txt", body: []byte("가의 새 내용")})
		fake.refuse = http.StatusServiceUnavailable
		l.cycle(ctx)
		if got := body(t, l, "drive/가.txt.md"); !strings.HasSuffix(got, "가의 내용\n") {
			t.Fatalf("옛 변환본이 사라졌다:\n%s", got)
		}
		fake.refuse = 0
		l.cycle(ctx)
		if got := body(t, l, "drive/가.txt.md"); !strings.HasSuffix(got, "가의 새 내용\n") {
			t.Fatalf("새 변환본이 아니다:\n%s", got)
		}

		// 서로 이름을 바꾸면 내용이 따라간다.
		a, b := *fake.files["d-a"], *fake.files["d-b"]
		a.name, b.name = "나.md", "가.txt"
		fake.set("d-a", a)
		fake.set("d-b", b)
		l.cycle(ctx)
		if got := body(t, l, "drive/나.md"); !strings.HasSuffix(got, "가의 새 내용\n") || strings.Contains(got, "title") {
			t.Fatalf("이름을 맞바꾼 결과가 다르다:\n%s", got)
		}

		// 디스크와 색인을 모두 잃어도 되살리고, 다시 변환해도 내용이 같으면 새 판이 생기지 않는다.
		tip := run(t, o.bare, "rev-parse", "main")
		rows, _ = ix.bySource(ctx, sourceDrive)
		for id := range rows {
			if err := ix.remove(ctx, sourceDrive, id); err != nil {
				t.Fatal(err)
			}
		}
		fake.drop("d-bad")
		cfg.Data = ""
		l = newLibrary(t, ix, cfg)
		if !strings.HasSuffix(body(t, l, "drive/나.md"), "가의 새 내용\n") {
			t.Fatal("되살린 변환본이 다르다")
		}
		l.cycle(ctx)
		if now := run(t, o.bare, "rev-parse", "main"); now != tip {
			t.Fatalf("내용이 같은데 커밋이 생겼다:\n%s", run(t, o.bare, "log", "--stat", tip+"..main"))
		}
		rows, _ = ix.bySource(ctx, sourceDrive)
		if len(rows) != 2 || rows["d-a"].Retry || rows["d-a"].Path != "drive/나.md" {
			t.Fatalf("되살린 색인이 다르다: %+v", rows)
		}

		// 드라이브에서 사라지면 origin에서도 사라진다.
		fake.drop("d-a")
		fake.drop("d-b")
		l.cycle(ctx)
		if got := o.files(t); got != "mine.md" {
			t.Fatalf("origin의 문서: %s", got)
		}
		if fake.problem != "" {
			t.Fatal(fake.problem)
		}
	})
}

// 여럿이 함께 내고 읽고 확인해도 모두 origin에 남는다.
func TestConcurrentUse(t *testing.T) {
	eachIndex(t, func(t *testing.T, ix index) {
		ctx := context.Background()
		o := newOrigin(t)
		l := newLibrary(t, ix, Config{GitDir: o.secrets})
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p := fmt.Sprintf("n/%02d.md", i)
				if _, err := l.Put(ctx, "s", p, p+"\n"); err != nil {
					t.Error(err)
				}
				if _, _, err := l.Search(ctx, Query{Pattern: "n/"}, 1<<20); err != nil {
					t.Error(err)
				}
				if i%4 == 0 {
					l.cycle(ctx)
				}
				if d, err := l.Read(ctx, p, "", 0); err != nil || !strings.HasSuffix(d.Markdown, p+"\n") {
					t.Errorf("%s: %v", p, err)
				}
			}()
		}
		wg.Wait()
		if n := strings.Count(o.files(t), ".md"); n != 12 {
			t.Errorf("origin에 %d건", n)
		}
	})
}
