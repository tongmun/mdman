package service

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// 승인된 것으로 치는 합성 신원이다.
const (
	testInstance = "mdman-test"
	testURI      = "spiffe://msgman.test/mdman-test"
)

// authority는 시험마다 새로 만드는 합성 CA다.
type authority struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// pair는 PEM으로 적은 인증서와 개인 키다.
type pair struct{ cert, key []byte }

func newAuthority(t *testing.T) *authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synthetic-ca"},
		NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &authority{t, cert, key}
}

func (a *authority) pem() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.cert.Raw})
}

func (a *authority) issue(template *x509.Certificate) pair {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	template.SerialNumber = big.NewInt(time.Now().UnixNano())
	template.NotBefore = time.Now().Add(-2 * time.Hour)
	template.KeyUsage = x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		a.t.Fatal(err)
	}
	return pair{
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
	}
}

func (a *authority) server(name string) pair {
	return a.issue(&x509.Certificate{NotAfter: time.Now().Add(time.Hour), DNSNames: []string{name},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
}

func (a *authority) client(uri string, notAfter time.Time) pair {
	a.t.Helper()
	u, err := url.Parse(uri)
	if err != nil {
		a.t.Fatal(err)
	}
	return a.issue(&x509.Certificate{NotAfter: notAfter, URIs: []*url.URL{u},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
}

// msgman은 MsgMan의 접속 조건과 등록·발행 응답만 흉내 낸 합성 서버다. 받은 메시지를 적어 둔다.
type msgman struct {
	mu     sync.Mutex
	frames []map[string]any
}

func (m *msgman) received() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.frames...)
}

func (m *msgman) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	peer := r.TLS.PeerCertificates[0]
	// 위임 헤더는 통문이 중계할 때만 붙는다. 직접 연결에 있으면 MsgMan이 거절한다.
	if r.URL.RequestURI() != "/ws" || len(r.Header.Values("X-Tongmun-Client-Cert")) != 0 || len(r.Header.Values("Authorization")) != 0 ||
		len(peer.URIs) != 1 || peer.URIs[0].String() != testURI {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	for {
		_, data, err := ws.Read(context.Background())
		if err != nil {
			return
		}
		var f map[string]any
		if json.Unmarshal(data, &f) != nil {
			return
		}
		m.mu.Lock()
		m.frames = append(m.frames, f)
		m.mu.Unlock()
		reply := map[string]any{"version": 1, "instance": f["instance"]}
		switch f["type"] {
		case "register":
			reply["type"] = "registered"
		case "publish":
			reply["type"], reply["instance"], reply["publisher"], reply["id"] = "accepted", testInstance, f["publisher"], f["id"]
		default:
			return
		}
		if data, err = json.Marshal(reply); err != nil || ws.Write(context.Background(), websocket.MessageText, data) != nil {
			return
		}
	}
}

// startMsgman은 clients가 발급한 클라이언트 인증서만 받는 서버를 띄우고 localhost로 접속할 주소를 돌려준다.
func startMsgman(t *testing.T, server pair, clients *authority) (*msgman, string) {
	t.Helper()
	cert, err := tls.X509KeyPair(server.cert, server.key)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(clients.cert)
	m := &msgman{}
	s := httptest.NewUnstartedServer(m)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return m, "wss://localhost:" + port + "/ws"
}

// configure는 Secret mdman-tongmun을 붙인 파드처럼 환경변수와 파일을 놓는다.
func configure(t *testing.T, address string, ca []byte, client pair) {
	t.Helper()
	dir := t.TempDir()
	for name, file := range map[string]struct {
		key  string
		data []byte
	}{
		"ca.crt":  {"TONGMUN_CLIENT_CA_FILE", ca},
		"tls.crt": {"TONGMUN_CLIENT_CERT_FILE", client.cert},
		"tls.key": {"TONGMUN_CLIENT_KEY_FILE", client.key},
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, file.data, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(file.key, path)
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("TONGMUN_CLIENT_INSTANCE", testInstance)
	t.Setenv("TONGMUN_CLIENT_URL", address)
}

// report는 결과를 한 번 알리고 그동안의 로그를 돌려준다.
func report(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	before := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(before)
	tell(context.Background(), "success", map[string]int64{"converted": 3})
	return out.String()
}

// 공용 통문 클라이언트가 자기 인증서로 MsgMan에 직접 붙어 등록하고 발행해야 한다.
func TestPublishDirectlyToMsgman(t *testing.T) {
	ca := newAuthority(t)
	m, address := startMsgman(t, ca.server("localhost"), ca)
	configure(t, address, ca.pem(), ca.client(testURI, time.Now().Add(time.Hour)))
	if logged := report(t); logged != "" {
		t.Errorf("로그: %s", logged)
	}
	frames := m.received()
	if len(frames) != 2 {
		t.Fatalf("받은 메시지: %v", frames)
	}
	if want := (map[string]any{"type": "register", "version": 1.0, "instance": testInstance,
		"publish":   []any{testInstance + ".result", testInstance + ".status"},
		"subscribe": []any{testInstance + ".status.requested"}}); !reflect.DeepEqual(frames[0], want) {
		t.Errorf("등록: %v", frames[0])
	}
	got := frames[1]
	if id, _ := got["id"].(string); id == "" {
		t.Error("발행에 id가 없다")
	}
	at, _ := got["occurred_at"].(string)
	if _, err := time.Parse(time.RFC3339, at); err != nil {
		t.Errorf("발행의 occurred_at: %q", at)
	}
	delete(got, "id")
	delete(got, "occurred_at")
	// kind와 recipient가 없으면 MsgMan은 구독자 모두에게 가는 보고로 다룬다.
	if want := (map[string]any{"type": "publish", "version": 1.0, "publisher": testInstance,
		"topic": testInstance + ".result", "subject": "sync",
		"payload": map[string]any{"app": "mdman", "operation": "sync", "outcome": "success",
			"counts": map[string]any{"converted": 3.0}}}); !reflect.DeepEqual(got, want) {
		t.Errorf("발행: %v", got)
	}
}

func TestRefusedCertificatesPublishNothing(t *testing.T) {
	ca, other := newAuthority(t), newAuthority(t)
	later := time.Now().Add(time.Hour)
	good := ca.client(testURI, later)
	for name, tt := range map[string]struct {
		server pair
		client pair
	}{
		"다른 CA의 서버":        {other.server("localhost"), good},
		"DNS 이름이 다른 서버":    {ca.server("msgman.msgman.svc"), good},
		"다른 CA의 클라이언트":     {ca.server("localhost"), other.client(testURI, later)},
		"만료된 클라이언트":        {ca.server("localhost"), ca.client(testURI, time.Now().Add(-time.Hour))},
		"승인되지 않은 URI SAN":  {ca.server("localhost"), ca.client("spiffe://msgman.test/other", later)},
		"클라이언트 인증서가 없는 설정": {ca.server("localhost"), pair{}},
	} {
		t.Run(name, func(t *testing.T) {
			m, address := startMsgman(t, tt.server, ca)
			configure(t, address, ca.pem(), tt.client)
			if logged := report(t); !strings.Contains(logged, "MsgMan에 결과를 알리지 못했다") {
				t.Errorf("로그: %q", logged)
			}
			if frames := m.received(); len(frames) != 0 {
				t.Errorf("메시지가 갔다: %v", frames)
			}
		})
	}
}

// 루프백 평문은 공용 통문 클라이언트가 받아 주므로 MDMan이 접속 전에 막아야 한다.
func TestPlainAddressIsNotDialed(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var dials atomic.Int32
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			conn.Close()
		}
	}()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TONGMUN_CLIENT_TOKEN_FILE", token)
	t.Setenv("TONGMUN_CLIENT_INSTANCE", testInstance)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("TONGMUN_CLIENT_URL", "ws://"+l.Addr().String()+"/ws")
	if logged := report(t); !strings.Contains(logged, "wss 주소가 아니다") || strings.Contains(logged, l.Addr().String()) {
		t.Errorf("로그: %q", logged)
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("평문으로 %d번 접속했다", n)
	}
}

func TestDirectAddress(t *testing.T) {
	for _, address := range []string{
		"wss://msgman.msgman.svc:8443/ws",
		"wss://msgman.msgman.svc.cluster.local:8443/ws",
		"wss://msgman.tongmun.svc:8443/ws",
		"wss://msgman.example.org:443/ws",
	} {
		if err := direct(address); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	for address, want := range map[string]string{
		"ws://msgman.msgman.svc:8443/ws":                  "wss 주소가 아니다",
		"https://msgman.msgman.svc:8443/ws":               "wss 주소가 아니다",
		"msgman.msgman.svc":                               "wss 주소가 아니다",
		"wss://%zz":                                       "wss 주소가 아니다",
		"wss://tongmun.tongmun.svc:8443/ws":               "통문의 주소다",
		"WSS://Tongmun.Tongmun.SVC:8443/ws":               "통문의 주소다",
		"wss://tongmun.tongmun:8443/ws":                   "통문의 주소다",
		"wss://tongmun.tongmun.svc.:8443/ws":              "통문의 주소다",
		"wss://tongmun.tongmun.svc.cluster.local:8443/ws": "통문의 주소다",
		"wss://tongmun-https.tongmun.svc:8444/ws":         "통문의 주소다",
		"wss://tongmun:8443/ws":                           "통문의 주소다",
		"wss://tongmun-https:8444/ws":                     "통문의 주소다",
	} {
		if err := direct(address); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// 통문의 옛 주소가 Secret에 남아 있으면 인증서가 맞아도 발행하지 않는다.
func TestOldTongmunAddressIsNotDialed(t *testing.T) {
	ca := newAuthority(t)
	configure(t, "wss://tongmun.tongmun.svc:8443/ws", ca.pem(), ca.client(testURI, time.Now().Add(time.Hour)))
	if logged := report(t); !strings.Contains(logged, "MsgMan에 결과를 알리지 않는다") || strings.Contains(logged, "알리지 못했다") {
		t.Errorf("로그: %q", logged)
	}
}
