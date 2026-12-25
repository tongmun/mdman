// Package service는 문서 보관소를 띄우고 원본을 확인한 결과를 MsgMan에 알린다. 요청을 받는 서버는 용골이 생성한 것이다.
package service

import (
	"context"
	"errors"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"github.com/tongmun/tongmun/go/pkg/tongmun"

	"mdman/pkg/library"
	"mdman/pkg/web"
)

func setting(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// running은 지금 도는 보관소다. 명령 하나가 한 번만 연다.
var running struct {
	library *library.Library
	stop    context.CancelFunc
	done    chan struct{}
}

// Open은 보관소를 열어 웹 열람에 내주고, 원본을 주기적으로 확인해 보관하고 푸시하는 일을 뒤에서 되풀이한다.
func Open(c tm.Context, _ tm.Backing) error {
	ctx, stop := context.WithCancel(tm.GoContext(c))
	interval, err := time.ParseDuration(setting("MDMAN_INTERVAL", "5m"))
	if err != nil {
		stop()
		return errors.New("MDMAN_INTERVAL은 10s 이상의 기간이어야 합니다. 예: 5m")
	}
	l, err := library.Open(ctx, library.Config{Data: setting("MDMAN_DATA", "/data"), GitDir: os.Getenv("MDMAN_GIT_DIR"),
		DriveDir: os.Getenv("MDMAN_DRIVE_DIR"), Interval: interval,
		OnSync: func(outcome string, counts map[string]int64) { tell(ctx, outcome, counts) }})
	if err != nil {
		stop()
		return err
	}
	done := make(chan struct{})
	running.library, running.stop, running.done = l, stop, done
	web.Use(l)
	go func() {
		defer close(done)
		l.Run(ctx)
	}()
	return nil
}

// Close는 하던 확인을 멈추고 기다린 뒤 보관소를 닫는다.
func Close(tm.Context, tm.Backing) error {
	web.Use(nil)
	running.stop()
	<-running.done
	running.library.Close()
	return nil
}

// direct는 TONGMUN_CLIENT_URL로 MsgMan에 직접 발행해도 되는지 본다. 평문과 통문의 Service 주소는 접속하기 전에 막는다.
// 주소의 나머지 꼴과 인증서는 공용 통문 클라이언트가 본다. 오류에는 주소를 넣지 않는다.
func direct(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" {
		return errors.New("TONGMUN_CLIENT_URL이 wss 주소가 아니다")
	}
	name, rest, _ := strings.Cut(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), ".")
	if (name == "tongmun" || name == "tongmun-https") &&
		(rest == "" || rest == "tongmun" || rest == "tongmun.svc" || strings.HasPrefix(rest, "tongmun.svc.")) {
		return errors.New("TONGMUN_CLIENT_URL이 통문의 주소다. MsgMan의 주소로 바꿔야 한다")
	}
	return nil
}

// tell은 확인 결과를 MsgMan에 직접 알린다. TONGMUN_CLIENT_URL이 없으면 아무 일도 하지 않는다.
// 주소가 틀렸거나 연결이 안 돼도 MDMan의 일은 계속한다.
func tell(ctx context.Context, outcome string, counts map[string]int64) {
	raw := os.Getenv("TONGMUN_CLIENT_URL")
	if raw == "" {
		return
	}
	if err := direct(raw); err != nil {
		log.Printf("MsgMan에 결과를 알리지 않는다: %v", err)
		return
	}
	session := tongmun.Start(ctx, "mdman", "sync", func(error) { log.Print("MsgMan에 결과를 알리지 못했다") })
	session.Report(outcome, counts)
	session.Close()
}

// Funcs는 Tangdown 업무가 부르는 함수다.
var Funcs = tm.Registry{
	"Open":  {Fn: Open, Usage: "in: {}\nout: {}\n"},
	"Close": {Fn: Close, Usage: "in: {}\nout: {}\n"},
}
