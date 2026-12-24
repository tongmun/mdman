# MDMan

MDMan은 문서를 Markdown으로 한곳에 모으고 찾게 해 주는 쿠버토문이다. 구글 드라이브의 원본을 변환한 것과 에이전트나 사람이 쓴 것을 함께 보관하는 것이 목표다. 문서의 주인은 MDMan이고, 판은 Git 저장소에 쌓아 [PushMan](https://github.com/tongmun/pushman)에 푸시한다.

```
구글 드라이브 ──(API)── MDMan ──(git push)── PushMan
                          └──(확인 결과)── 통문
```

책상에서 쓰는 [park-jun-woo/mdman](https://github.com/park-jun-woo/mdman)과는 다른 프로그램이다. [라이선스](LICENSE) · [제3자 고지](NOTICE)

## 지금 되는 것과 안 되는 것

**지금은 밖에서 MDMan에 문서를 넣거나, MDMan을 통해 읽고 찾고 보고를 받는 길이 없다.** 자체 HTTPS 문과 `mdman search`·`read`·`report` 명령은 없앴다. 그 일은 [통문](https://github.com/tongmun/tongmun)을 통하기로 했으나, 통문을 구독하는 업무가 아직 없다. 넣기, 읽기, 찾기, 보고의 알맹이는 `yongol/cli/custom/pkg/library/`에 있지만 부르는 곳이 없다.

| 하는 일 | 상태 |
|---|---|
| 드라이브의 원본을 Markdown으로 변환해 Git 저장소에 보관 | 된다 |
| 보관한 문서를 PushMan에 푸시 | 된다. PushMan의 저장소를 받으면 문서를 볼 수 있다 |
| 확인 결과를 통문에 알리기 | 된다 |
| 에이전트나 사람이 쓴 문서 받기 | 아직 길이 없다 |
| MDMan을 통한 읽기, 찾기, 보고 | 아직 길이 없다 |

- 문서 맨 위의 프런트매터에 MDMan이 출처, 낸 쪽, 시각을 적는다.
- 변환본은 `drive/` 아래에 둔다. PDF 스캔본과 그림은 변환하지 않고 색인에 "OCR 대기"로 적는다. 한글 파일(`.hwp`, `.hwpx`)은 변환하지 못한다.
- 이미 보관된 문서라도 `.gitattributes/a.md`처럼 경로에 Git의 이름(`.git`, `.gitmodules`, `.gitattributes`와 그 변형)이 들어 있으면 같은 이름으로 고쳐 낼 수 없다. 읽고 찾는 것은 된다.

## Kubernetes에 올리기

매니페스트(`k8s/`)는 표준 자원만 쓴다. 비밀 값은 매니페스트에 없고 아래 Secret에만 둔다. 명령은 저장소 루트에서 실행한다. 빌드 확인 환경은 용골 1.1.0과 Go 1.27이다.

1. 이미지를 만들어 클러스터가 받을 수 있는 저장소에 올린다. 다른 저장소를 쓰면 `k8s/kustomization.yaml`의 `images`를 고친다.

```sh
yongl gen yongol artifacts
(cd artifacts/backend && go test ./... && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o mdman ./cmd/mdman)
docker build -t localhost:30500/mdman:0.1.0 .
docker push localhost:30500/mdman:0.1.0
```

2. `kubectl apply -f k8s/namespace.yaml`을 실행하고, [통문 저장소의 공용 PostgreSQL 안내](https://github.com/tongmun/tongmun/blob/main/k8s/postgres/README.md)를 `NAME=mdman`으로 따라 데이터베이스, 계정, Secret `mdman-db`를 만든다.
3. 나머지 Secret을 만든다.

| Secret | 키 | 없으면 |
|---|---|---|
| `mdman-tongmun` | `url`(클러스터 안은 `wss://tongmun.tongmun.svc:8443/ws`), `instance`(승인된 이름), `ca.crt`(통문 서버의 CA), `tls.crt`, `tls.key`(클라이언트 인증서와 키) | 결과를 알리지 않는다. 다른 일은 그대로 한다 |
| `mdman-git` | `url`(PushMan의 저장소. 예: `ssh://git@pushman.pushman.svc:2222/docs.git`), `ssh-privatekey`(PushMan에 등록한 키), `known_hosts`(PushMan의 호스트 키) | 푸시하지 않고 MDMan의 디스크에만 보관한다. 지금은 꺼내 볼 길이 없다 |
| `mdman-drive` | `credentials.json`(볼 폴더만 공유한 서비스 계정의 키), `folder_id` | 드라이브를 확인하지 않는다 |

4. 통문에 알리려면 인스턴스의 승인에 발행 주제 `<인스턴스>.result`, `<인스턴스>.status`와 구독 주제 `<인스턴스>.status.requested`를 넣는다. **승인을 먼저 고치고 새 판을 올린다.** 승인되지 않은 주제가 하나라도 있으면 통문이 등록을 통째로 거절한다. 절차는 통문 README의 "승인과 철회"에 있다.

5. 올린다.

```sh
kubectl apply -k k8s
kubectl -n mdman rollout status deployment/mdman
```

### 설정

| 환경변수 | 쓰임 |
|---|---|
| `MDMAN_DATA` | 문서를 보관하는 폴더. 고정 디스크여야 한다. 기본 `/data` |
| `MDMAN_INTERVAL` | 드라이브 확인과 밀린 푸시의 간격. 기본 `5m`, 10초 이상 |
| `MDMAN_GIT_DIR`, `MDMAN_DRIVE_DIR` | Secret `mdman-git`, `mdman-drive`를 붙인 폴더 |
| `PGHOST`, `PGPORT`, `PGUSER`, `PGDATABASE`, `PGPASSFILE` | 색인과 상태를 둘 PostgreSQL |
| `TONGMUN_CLIENT_URL`, `TONGMUN_CLIENT_INSTANCE`, `TONGMUN_CLIENT_CA_FILE`, `TONGMUN_CLIENT_CERT_FILE`, `TONGMUN_CLIENT_KEY_FILE` | 통문 연결. `TONGMUN_CLIENT_URL`이 없으면 접속하지 않는다 |
| `XDG_CACHE_HOME` | 통문 세션이 잠금 파일을 둘 폴더. 쓸 수 있어야 한다 |

### 운영에서 알아 둘 것

- 통문에는 바뀐 것이 있는 확인이 끝날 때만 잠깐 접속해 건수를 알린다. 닿지 않으면 그 결과는 다시 보내지 않는다. 변환과 보관은 계속한다.
- PushMan에 닿지 않으면 디스크에 보관하고 다음 확인 때 다시 푸시한다.
- 파드는 하나만 돈다. 포트를 열지 않으므로 생사 확인용 탐침이 없다. 상태는 로그와 PostgreSQL의 `mdman.documents`, `mdman.sources` 표로 본다.

## 명세 위치

| 경로 | 내용 |
|---|---|
| `yongol/cli/api/opencli.yaml`, `yongol/cli/features.yaml` | 명령(`mdman serve`)과 기능 |
| `yongol/cli/services/policy/` | 변환과 보관 정책 |
| `yongol/cli/custom/pkg/service/` | 보관소를 띄우고 결과를 통문에 알리기 |
| `yongol/cli/custom/pkg/library/` | 문서 보관과 푸시, 드라이브 변환, 읽기, 찾기, 보고 |
| `yongol/cli/custom/go.mod` | 직접 의존성의 버전 |

## 라이선스

MDMan의 명세와 구현은 [MIT 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다.
