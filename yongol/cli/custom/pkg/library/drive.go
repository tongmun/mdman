package library

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	// 이미지에 운영체제의 인증서 묶음이 없어도 구글의 인증서를 검증할 수 있게 한다.
	_ "golang.org/x/crypto/x509roots/fallback"
)

const (
	driveAPI   = "https://www.googleapis.com/drive/v3"
	driveScope = "https://www.googleapis.com/auth/drive.readonly"

	mimeFolder   = "application/vnd.google-apps.folder"
	mimeDocument = "application/vnd.google-apps.document"
	mimeSheet    = "application/vnd.google-apps.spreadsheet"
	mimeSlides   = "application/vnd.google-apps.presentation"
	mimeNative   = "application/vnd.google-apps."

	// 원본 하나의 최대 크기. 넘으면 받지 않고 실패로 적는다.
	maxSource = 256 << 20
)

// 구글 문서류를 내보낼 형식. 글 문서는 Markdown으로 바로 받고, 표와 발표 자료는 오피스 형식으로 받아 변환한다.
var exportAs = map[string]struct{ mime, ext string }{
	mimeDocument: {"text/markdown", ".md"},
	mimeSheet:    {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx"},
	mimeSlides:   {"application/vnd.openxmlformats-officedocument.presentationml.presentation", ".pptx"},
}

// errTransient는 다음 확인 때 다시 해 볼 만한 실패다(통신, 한도, 서버 오류).
var errTransient = errors.New("transient")

type serviceAccount struct {
	Email    string `json:"client_email"`
	Key      string `json:"private_key"`
	TokenURI string `json:"token_uri"`
}

// drive는 드라이브 API를 읽기 전용 범위로 부른다.
type drive struct {
	http    *http.Client
	api     string
	account serviceAccount
	key     *rsa.PrivateKey
	token   string
	until   time.Time
}

type driveFile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Mime     string `json:"mimeType"`
	MD5      string `json:"md5Checksum"`
	Modified string `json:"modifiedTime"`
	Size     string `json:"size"`
	// 아래는 MDMan이 채운다.
	rel string // 지정한 폴더에서 본 경로
}

func (f driveFile) fingerprint() string { return f.MD5 + "|" + f.Modified + "|" + f.Size }

// newDrive는 서비스 계정 키(JSON)로 클라이언트를 만든다. api가 비면 구글의 주소를 쓴다.
func newDrive(credentials []byte, api string, client *http.Client) (*drive, error) {
	var a serviceAccount
	if json.Unmarshal(credentials, &a) != nil || a.Email == "" || a.Key == "" || a.TokenURI == "" {
		return nil, errors.New("credentials.json이 서비스 계정 키가 아니다(client_email, private_key, token_uri)")
	}
	block, _ := pem.Decode([]byte(a.Key))
	if block == nil {
		return nil, errors.New("credentials.json의 private_key를 읽지 못했다")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("credentials.json의 private_key를 읽지 못했다")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("credentials.json의 private_key가 RSA 키가 아니다")
	}
	if api == "" {
		api = driveAPI
	}
	return &drive{http: client, api: strings.TrimRight(api, "/"), account: a, key: key}, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// authorize는 서비스 계정 키로 서명한 요청을 내고 접근 토큰을 받는다. 범위는 읽기 전용이다.
func (d *drive) authorize(ctx context.Context) error {
	if d.token != "" && time.Now().Before(d.until) {
		return nil
	}
	now := time.Now()
	claims, _ := json.Marshal(map[string]any{"iss": d.account.Email, "scope": driveScope, "aud": d.account.TokenURI,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	unsigned := b64([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + b64(claims)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, d.key, crypto.SHA256, sum[:])
	if err != nil {
		return errors.New("드라이브 자격으로 서명하지 못했다")
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {unsigned + "." + b64(sig)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.account.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("credentials.json의 token_uri가 주소가 아니다")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := d.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: 구글 인증 서버에 닿지 못했다", errTransient)
	}
	defer res.Body.Close()
	var out struct {
		Token   string `json:"access_token"`
		Seconds int64  `json:"expires_in"`
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("%w: 구글 인증 서버가 %d로 답했다", errTransient, res.StatusCode)
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &out) != nil || out.Token == "" {
		return fmt.Errorf("구글이 드라이브 자격을 받지 않았다(HTTP %d)", res.StatusCode)
	}
	d.token = out.Token
	d.until = now.Add(time.Duration(out.Seconds)*time.Second - time.Minute)
	return nil
}

// get은 드라이브 API를 한 번 부른다. 성공하면 본문을 닫는 일은 부른 쪽이 맡는다.
func (d *drive) get(ctx context.Context, path string, query url.Values) (*http.Response, error) {
	if err := d.authorize(ctx); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.api+path+"?"+query.Encode(), nil)
	if err != nil {
		return nil, errors.New("드라이브 API 주소가 올바르지 않다")
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	res, err := d.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: 드라이브에 닿지 못했다", errTransient)
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	res.Body.Close()
	reason := driveReason(body)
	switch {
	case res.StatusCode >= 500, res.StatusCode == http.StatusTooManyRequests,
		res.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(reason), "ratelimit"):
		return nil, fmt.Errorf("%w: 드라이브가 %d로 답했다", errTransient, res.StatusCode)
	case res.StatusCode == http.StatusUnauthorized:
		d.token = ""
		return nil, fmt.Errorf("%w: 드라이브가 토큰을 받지 않았다", errTransient)
	}
	if reason != "" {
		return nil, fmt.Errorf("드라이브가 %d로 답했다(%s)", res.StatusCode, reason)
	}
	return nil, fmt.Errorf("드라이브가 %d로 답했다", res.StatusCode)
}

// driveReason은 오류 본문에서 구글이 정한 사유 이름만 꺼낸다. 문장은 옮기지 않는다.
func driveReason(body []byte) string {
	var e struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || len(e.Error.Errors) == 0 {
		return ""
	}
	return e.Error.Errors[0].Reason
}

func (d *drive) json(ctx context.Context, path string, query url.Values, out any) error {
	res, err := d.get(ctx, path, query)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(out) != nil {
		return fmt.Errorf("%w: 드라이브의 답을 읽지 못했다", errTransient)
	}
	return nil
}

// startToken은 "지금부터 바뀌는 것"을 물을 때 쓸 표식을 받는다.
func (d *drive) startToken(ctx context.Context) (string, error) {
	var out struct {
		Token string `json:"startPageToken"`
	}
	err := d.json(ctx, "/changes/startPageToken", url.Values{"supportsAllDrives": {"true"}}, &out)
	if err == nil && out.Token == "" {
		err = fmt.Errorf("%w: 드라이브가 변경 표식을 주지 않았다", errTransient)
	}
	return out.Token, err
}

// changedSince는 표식 이후에 바뀐 것이 있는지와 다음에 쓸 표식을 돌려준다.
func (d *drive) changedSince(ctx context.Context, token string) (bool, string, error) {
	changed := false
	for {
		var out struct {
			Next    string            `json:"nextPageToken"`
			Start   string            `json:"newStartPageToken"`
			Changes []json.RawMessage `json:"changes"`
		}
		err := d.json(ctx, "/changes", url.Values{"pageToken": {token}, "pageSize": {"1000"}, "fields": {"nextPageToken,newStartPageToken,changes(fileId)"},
			"supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"}}, &out)
		if err != nil {
			return false, "", err
		}
		changed = changed || len(out.Changes) > 0
		if out.Next == "" {
			if out.Start == "" {
				return false, "", fmt.Errorf("%w: 드라이브가 다음 변경 표식을 주지 않았다", errTransient)
			}
			return changed, out.Start, nil
		}
		token = out.Next
	}
}

// tree는 폴더 아래의 파일을 모두 모은다. 폴더 자체는 결과에 넣지 않는다.
func (d *drive) tree(ctx context.Context, root string) ([]driveFile, error) {
	type folder struct{ id, rel string }
	var files []driveFile
	seen := map[string]bool{root: true}
	for queue := []folder{{root, ""}}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		page := ""
		for {
			var out struct {
				Next  string      `json:"nextPageToken"`
				Files []driveFile `json:"files"`
			}
			q := url.Values{"q": {"'" + strings.ReplaceAll(at.id, "'", "\\'") + "' in parents and trashed = false"}, "pageSize": {"1000"},
				"fields": {"nextPageToken,files(id,name,mimeType,md5Checksum,modifiedTime,size)"}, "orderBy": {"name"},
				"supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"}}
			if page != "" {
				q.Set("pageToken", page)
			}
			if err := d.json(ctx, "/files", q, &out); err != nil {
				return nil, err
			}
			for _, f := range out.Files {
				if f.ID == "" || seen[f.ID] {
					continue
				}
				seen[f.ID] = true
				f.rel = cleanName(f.Name)
				if at.rel != "" {
					f.rel = at.rel + "/" + f.rel
				}
				if f.Mime == mimeFolder {
					queue = append(queue, folder{f.ID, f.rel})
					continue
				}
				files = append(files, f)
			}
			if page = out.Next; page == "" {
				break
			}
		}
	}
	return files, nil
}

// fetch는 원본을 임시 파일로 받는다. 구글 문서류는 exportAs의 형식으로 내보내 받는다.
// 돌려준 파일은 부른 쪽이 닫고 지운다.
func (d *drive) fetch(ctx context.Context, f driveFile, dir string) (*os.File, int64, error) {
	path, query := "/files/"+url.PathEscape(f.ID), url.Values{"alt": {"media"}, "supportsAllDrives": {"true"}}
	if as, ok := exportAs[f.Mime]; ok {
		path, query = path+"/export", url.Values{"mimeType": {as.mime}}
	}
	res, err := d.get(ctx, path, query)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	tmp, err := os.CreateTemp(dir, "source-*")
	if err != nil {
		return nil, 0, fmt.Errorf("%w: 임시 파일을 만들지 못했다", errTransient)
	}
	n, err := io.Copy(tmp, io.LimitReader(res.Body, maxSource+1))
	if err == nil && n > maxSource {
		err = errors.New("원본이 256MiB보다 크다")
	} else if err != nil {
		err = fmt.Errorf("%w: 원본을 받다가 끊겼다", errTransient)
	}
	if err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return nil, 0, err
	}
	return tmp, n, nil
}
