package service

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

func TestInterval(t *testing.T) {
	t.Setenv("MDMAN_DATA", t.TempDir())
	for _, bad := range []string{"빨리", "1s"} {
		t.Setenv("MDMAN_INTERVAL", bad)
		if err := Serve(tm.NewContext(), nil); err == nil || !strings.Contains(err.Error(), "MDMAN_INTERVAL") {
			t.Errorf("간격 %s: %v", bad, err)
		}
	}
}

// 통문이 응답하지 않아도 원본 확인을 오래 붙잡지 않아야 한다.
func TestSilentTongmunDoesNotBlock(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("TONGMUN_CLIENT_INSTANCE", "mdman-test")
	for _, url := range []string{"", "ws://" + l.Addr().String() + "/ws"} {
		t.Setenv("TONGMUN_CLIENT_URL", url)
		began := time.Now()
		tell(context.Background(), "success", map[string]int64{"converted": 1})
		if d := time.Since(began); d > 6*time.Second {
			t.Errorf("%q: %s 동안 붙잡았다", url, d)
		}
	}
}
