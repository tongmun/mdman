// Package service는 문서 보관소를 띄우고 원본을 확인한 결과를 통문에 알린다. 문을 열지 않는다.
package service

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"github.com/tongmun/tongmun/go/pkg/tongmun"

	"mdman/pkg/library"
)

func setting(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// Serve는 보관소를 열고, 끝날 때까지 원본을 주기적으로 확인해 보관하고 푸시한다.
func Serve(c tm.Context, _ tm.Backing) error {
	ctx := tm.GoContext(c)
	interval, err := time.ParseDuration(setting("MDMAN_INTERVAL", "5m"))
	if err != nil {
		return errors.New("MDMAN_INTERVAL은 10s 이상의 기간이어야 합니다. 예: 5m")
	}
	l, err := library.Open(ctx, library.Config{Data: setting("MDMAN_DATA", "/data"), GitDir: os.Getenv("MDMAN_GIT_DIR"),
		DriveDir: os.Getenv("MDMAN_DRIVE_DIR"), Interval: interval,
		OnSync: func(outcome string, counts map[string]int64) { tell(ctx, outcome, counts) }})
	if err != nil {
		return err
	}
	defer l.Close()
	l.Run(ctx)
	return nil
}

// tell은 확인 결과를 통문에 알린다. 통문 세션은 TONGMUN_CLIENT_URL이 없으면 아무 일도 하지 않는다.
// 연결이 안 돼도 MDMan의 일은 계속한다.
func tell(ctx context.Context, outcome string, counts map[string]int64) {
	session := tongmun.Start(ctx, "mdman", "sync", func(error) { log.Print("통문에 결과를 알리지 못했다") })
	session.Report(outcome, counts)
	session.Close()
}

// Funcs는 Tangdown 업무가 부르는 함수다.
var Funcs = tm.Registry{
	"Serve": {Fn: Serve, Usage: "in: {}\nout: {}\n"},
}
