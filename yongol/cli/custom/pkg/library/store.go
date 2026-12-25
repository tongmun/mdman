package library

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 원본의 종류. 누가 내서 Git에만 있는 것(git)과 드라이브의 원본을 변환한 것(drive)을 가른다.
const (
	sourceGit   = "git"
	sourceDrive = "drive"
)

// 문서의 상태.
const (
	stateReady       = "ready"       // 읽을 수 있는 Markdown이 있다
	statePending     = "ocr-pending" // OCR이 필요해 변환하지 않았다
	stateUnsupported = "unsupported" // 변환기가 없는 형식이다
	stateEmpty       = "empty"       // 변환했으나 글자가 없다
	stateFailed      = "failed"      // 받거나 변환하지 못했다
)

// 원본의 확인 상태.
const (
	statusOK            = "ok"
	statusNoCredentials = "no-credentials"
	statusError         = "error"
)

const schema = `
CREATE SCHEMA IF NOT EXISTS mdman;
CREATE TABLE IF NOT EXISTS mdman.documents(
  source text NOT NULL CHECK (source IN ('git','drive')),
  origin text NOT NULL,
  name text NOT NULL,
  mime text NOT NULL DEFAULT '',
  fingerprint text NOT NULL,
  state text NOT NULL CHECK (state IN ('ready','ocr-pending','unsupported','empty','failed')),
  detail text NOT NULL DEFAULT '',
  path text UNIQUE,
  revision text NOT NULL DEFAULT '',
  origin_time timestamptz,
  indexed_at timestamptz NOT NULL,
  bytes bigint NOT NULL DEFAULT 0,
  retry boolean NOT NULL DEFAULT false,
  PRIMARY KEY(source, origin),
  CHECK ((state = 'ready') = (path IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS mdman.sources(
  source text PRIMARY KEY CHECK (source IN ('git','drive')),
  cursor text NOT NULL DEFAULT '',
  status text NOT NULL CHECK (status IN ('ok','no-credentials','error')),
  detail text NOT NULL DEFAULT '',
  checked_at timestamptz NOT NULL,
  synced_at timestamptz
);
-- 웹에서 읽어도 되는 사람. 줄이 없으면 아무도 읽지 못한다. 색인의 줄은 Git에 맞춰 지웠다 다시 만들 수 있어 외래 키를 걸지 않는다.
CREATE TABLE IF NOT EXISTS mdman.grants(
  source text NOT NULL CHECK (source IN ('git','drive')),
  origin text NOT NULL,
  email text NOT NULL CHECK (email <> '' AND email = lower(email)),
  PRIMARY KEY(source, origin, email)
);`

// document는 색인의 한 줄이다. origin은 낸 문서에서는 경로, 드라이브에서는 파일 ID다.
// path는 저장소 안의 Markdown 경로이고 읽을 Markdown이 없으면 빈 문자열이다. revision은 그 Markdown의 blob 해시다.
// 커밋 해시는 앞선 커밋이 물리면 바뀌므로 쓰지 않는다. 읽을 수 있는데 detail이 있으면 앞 판을 보여 주고 있거나 본문 밖의 것이 일부 빠졌다는 뜻이다.
type document struct {
	Source, Origin, Name, Mime string
	Fingerprint, State, Detail string
	Path, Revision             string
	OriginTime                 time.Time
	IndexedAt                  time.Time
	Bytes                      int64
	Retry                      bool
}

type sourceState struct {
	Source, Cursor, Status, Detail string
	CheckedAt                      time.Time
	SyncedAt                       time.Time
}

// index는 색인과 상태를 두는 곳이다. 실제로는 PostgreSQL이고, 단위 시험에서는 메모리로 바꿔 끼운다.
type index interface {
	bySource(ctx context.Context, source string) (map[string]document, error)
	all(ctx context.Context) ([]document, error)
	byPath(ctx context.Context, path string) (document, bool, error)
	granted(ctx context.Context, email string) ([]document, error)
	grantedPath(ctx context.Context, email, path string) (document, bool, error)
	put(ctx context.Context, d document) error
	remove(ctx context.Context, source, origin string) error
	source(ctx context.Context, source string) (sourceState, error)
	mark(ctx context.Context, source, status, detail, cursor string, synced bool, now time.Time) error
	forget(ctx context.Context, source string) error
}

type store struct{ db *pgxpool.Pool }

func openStore(ctx context.Context) (*store, error) {
	if os.Getenv("PGDATABASE") == "" {
		return nil, errors.New("PGDATABASE를 지정하세요")
	}
	pool, err := pgxpool.New(ctx, "")
	if err != nil {
		return nil, errors.New("PostgreSQL 설정을 확인하세요")
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := pool.Exec(c, schema); err != nil {
		pool.Close()
		return nil, errors.New("PostgreSQL에 닿지 못했거나 색인 테이블을 만들지 못했습니다")
	}
	return &store{pool}, nil
}

func (s *store) close() { s.db.Close() }

const documentColumns = `source, origin, name, mime, fingerprint, state, detail, COALESCE(path,''), revision, origin_time, indexed_at, bytes, retry`

func scanDocuments(rows pgx.Rows) ([]document, error) {
	defer rows.Close()
	var out []document
	for rows.Next() {
		var d document
		var at *time.Time
		if err := rows.Scan(&d.Source, &d.Origin, &d.Name, &d.Mime, &d.Fingerprint, &d.State, &d.Detail, &d.Path, &d.Revision, &at, &d.IndexedAt, &d.Bytes, &d.Retry); err != nil {
			return nil, err
		}
		if at != nil {
			d.OriginTime = *at
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// bySource는 한 원본의 기록을 모두 origin으로 찾을 수 있게 돌려준다.
func (s *store) bySource(ctx context.Context, source string) (map[string]document, error) {
	rows, err := s.db.Query(ctx, `SELECT `+documentColumns+` FROM mdman.documents WHERE source=$1`, source)
	if err != nil {
		return nil, err
	}
	list, err := scanDocuments(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[string]document, len(list))
	for _, d := range list {
		out[d.Origin] = d
	}
	return out, nil
}

// all은 보고에 쓸 기록 전부를 원본과 이름 순으로 돌려준다.
func (s *store) all(ctx context.Context) ([]document, error) {
	rows, err := s.db.Query(ctx, `SELECT `+documentColumns+` FROM mdman.documents ORDER BY source, name, origin`)
	if err != nil {
		return nil, err
	}
	return scanDocuments(rows)
}

// byPath는 그 경로의 Markdown을 가리키는 기록을 찾는다.
func (s *store) byPath(ctx context.Context, path string) (document, bool, error) {
	rows, err := s.db.Query(ctx, `SELECT `+documentColumns+` FROM mdman.documents WHERE path=$1`, path)
	if err != nil {
		return document{}, false, err
	}
	list, err := scanDocuments(rows)
	if err != nil || len(list) == 0 {
		return document{}, false, err
	}
	return list[0], true, nil
}

// grantedWhere는 읽을 수 있는 문서 가운데 $1에게 허용된 것만 고른다.
const grantedWhere = ` FROM mdman.documents d WHERE state='ready' AND EXISTS (
 SELECT 1 FROM mdman.grants g WHERE g.source=d.source AND g.origin=d.origin AND g.email=$1)`

// granted는 그 사람이 읽을 수 있는 문서를 경로 순으로 돌려준다.
func (s *store) granted(ctx context.Context, email string) ([]document, error) {
	rows, err := s.db.Query(ctx, `SELECT `+documentColumns+grantedWhere+` ORDER BY path COLLATE "C"`, email)
	if err != nil {
		return nil, err
	}
	return scanDocuments(rows)
}

// grantedPath는 그 경로의 문서를 그 사람이 읽을 수 있을 때만 찾는다.
func (s *store) grantedPath(ctx context.Context, email, path string) (document, bool, error) {
	rows, err := s.db.Query(ctx, `SELECT `+documentColumns+grantedWhere+` AND path=$2`, email, path)
	if err != nil {
		return document{}, false, err
	}
	list, err := scanDocuments(rows)
	if err != nil || len(list) == 0 {
		return document{}, false, err
	}
	return list[0], true, nil
}

func (s *store) put(ctx context.Context, d document) error {
	var path *string
	if d.Path != "" {
		path = &d.Path
	}
	var at *time.Time
	if !d.OriginTime.IsZero() {
		at = &d.OriginTime
	}
	_, err := s.db.Exec(ctx, `INSERT INTO mdman.documents(source, origin, name, mime, fingerprint, state, detail, path, revision, origin_time, indexed_at, bytes, retry)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
ON CONFLICT (source, origin) DO UPDATE SET name=EXCLUDED.name, mime=EXCLUDED.mime, fingerprint=EXCLUDED.fingerprint, state=EXCLUDED.state,
 detail=EXCLUDED.detail, path=EXCLUDED.path, revision=EXCLUDED.revision, origin_time=EXCLUDED.origin_time, indexed_at=EXCLUDED.indexed_at,
 bytes=EXCLUDED.bytes, retry=EXCLUDED.retry`,
		d.Source, d.Origin, d.Name, d.Mime, d.Fingerprint, d.State, d.Detail, path, d.Revision, at, d.IndexedAt, d.Bytes, d.Retry)
	return err
}

func (s *store) remove(ctx context.Context, source, origin string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM mdman.documents WHERE source=$1 AND origin=$2`, source, origin)
	return err
}

func (s *store) source(ctx context.Context, source string) (sourceState, error) {
	st := sourceState{Source: source}
	var synced *time.Time
	err := s.db.QueryRow(ctx, `SELECT cursor, status, detail, checked_at, synced_at FROM mdman.sources WHERE source=$1`, source).
		Scan(&st.Cursor, &st.Status, &st.Detail, &st.CheckedAt, &synced)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	if synced != nil {
		st.SyncedAt = *synced
	}
	return st, err
}

// mark는 원본을 확인한 결과를 적는다. cursor가 비어 있지 않으면 다음 확인의 기준으로 적고,
// synced가 참이면 색인에 반영한 시각도 바꾼다.
func (s *store) mark(ctx context.Context, source, status, detail, cursor string, synced bool, now time.Time) error {
	_, err := s.db.Exec(ctx, `INSERT INTO mdman.sources(source, cursor, status, detail, checked_at, synced_at)
VALUES ($1, $4, $2, $3, $6, CASE WHEN $5 THEN $6::timestamptz END)
ON CONFLICT (source) DO UPDATE SET status=EXCLUDED.status, detail=EXCLUDED.detail, checked_at=EXCLUDED.checked_at,
 cursor=CASE WHEN $4 <> '' THEN $4 ELSE mdman.sources.cursor END,
 synced_at=CASE WHEN $5 THEN $6::timestamptz ELSE mdman.sources.synced_at END`,
		source, status, detail, cursor, synced, now)
	return err
}

// forget은 원본의 기준을 지워 다음 확인 때 처음부터 다시 맞추게 한다.
func (s *store) forget(ctx context.Context, source string) error {
	_, err := s.db.Exec(ctx, `UPDATE mdman.sources SET cursor='' WHERE source=$1`, source)
	return err
}
