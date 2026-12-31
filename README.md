# MDMan

![버전 v0.0.1](https://img.shields.io/badge/version-v0.0.1-444444) [![통문 설치판 v0.0.1](https://img.shields.io/badge/tongctl-v0.0.1-222222)](https://github.com/tongmun/tongctl/releases/tag/v0.0.1)

MDMan은 문서를 Markdown으로 한곳에 모으고 찾게 해 주는 쿠버토문이다. 구글 드라이브의 원본을 변환한 것과 에이전트나 사람이 쓴 것을 함께 보관하는 것이 목표다. 문서의 주인은 MDMan이고, 판은 Git 저장소에 쌓아 [PushMan](https://github.com/tongmun/pushman)에 푸시한다.

```
구글 드라이브 ──(API)── MDMan ──(git push)── PushMan
                          └──(확인 결과, WSS 상호 TLS)── MsgMan
브라우저 ──(HTTPS, 로그인)── 통문 ──(열람 요청, 클러스터 안 HTTP)── MDMan
```

확인 결과는 통문을 거치지 않고 클러스터 안의 [MsgMan](https://github.com/tongmun/msgman)에 직접 발행한다. 웹 열람만 통문을 거친다.

책상에서 쓰는 [park-jun-woo/mdman](https://github.com/park-jun-woo/mdman)과는 다른 프로그램이다. [라이선스](LICENSE) · [제3자 고지](NOTICE)

## 지금 되는 것과 안 되는 것

**사람은 [통문](https://github.com/tongmun/tongmun)에 로그인해 웹으로 문서를 읽고 찾는다.** MDMan은 밖으로 여는 포트가 없고 통문이 넘긴 요청에만 답한다. 에이전트나 사람이 쓴 문서를 넣는 길과 보고를 받는 길은 아직 없다. **MsgMan에서 문서나 명령을 받아 처리하는 업무는 구현하지 않았다.** 알맹이는 `yongol/cli/custom/pkg/library/`에 있지만 부르는 곳이 없다.

| 하는 일 | 상태 |
|---|---|
| 드라이브의 원본을 Markdown으로 변환해 Git 저장소에 보관 | 된다 |
| 보관한 문서를 PushMan에 푸시 | 된다. PushMan의 저장소를 받으면 문서를 볼 수 있다 |
| 확인 결과를 MsgMan에 직접 알리기 | 된다 |
| 웹에서 폴더 보기, 찾기, 읽기 | 구현했다. 아래 세 기능을 갖춘 용골로 생성해야 한다. [허용한 문서](#문서마다-읽을-사람-정하기)만 보인다 |
| 에이전트나 사람이 쓴 문서 받기 | 아직 길이 없다 |
| 에이전트의 읽기와 찾기, 보고 | 아직 길이 없다 |

웹 열람을 생성하려면 아래 세 기능을 지원하는 용골이 필요하다. 로컬에서 확인한 1.1.0 실행 파일도 빌드에 따라 지원 여부가 달랐다. 판 번호만으로 판단하지 않는다.

1. 매니페스트의 `backend.auth.type: tongmun`
2. `/`로 끝나는 경로(`/mdman/`)
3. 통문 방식의 접속 로그에서 쿼리 빼기. 없어도 생성은 될 수 있지만 [찾은 말과 문서의 경로가 로그에 남는다](#신뢰-경계)

- 문서 맨 위의 프런트매터에 MDMan이 출처, 낸 쪽, 시각을 적는다.
- 변환본은 `drive/` 아래에 둔다. PDF 스캔본과 그림은 변환하지 않고 색인에 "OCR 대기"로 적는다. 한글 파일(`.hwp`, `.hwpx`)은 변환하지 못한다.
- 이미 보관된 문서라도 `.gitattributes/a.md`처럼 경로에 Git의 이름(`.git`, `.gitmodules`, `.gitattributes`와 그 변형)이 들어 있으면 같은 이름으로 고쳐 낼 수 없다. 읽고 찾는 것은 된다.

## 웹 열람

외부 기준 주소는 `https://jw.tongmun.com/mdman/`이다. 통문에 MDMan을 등록하고 사용자에게 서비스 접근과 문서 열람을 각각 허용해야 한다. 아래는 구현된 경로이며 운영 공개 여부는 별도로 확인해야 한다. 첨부 파일은 제공하지 않는다.

| 경로 | 응답 |
|---|---|
| `GET /mdman/` | 읽기 화면. 누구에게나 같은 HTML이고 문서의 정보는 없다 |
| `GET /api/mdman/folders?path=` | 폴더 하나의 바로 아래. `path`를 비우면 맨 위 |
| `GET /api/mdman/search?q=` | 문서의 이름과 본문에서 찾기 |
| `GET /api/mdman/document?path=` | 문서 하나의 확정본을 안전한 HTML로 바꾼 것 |

계약은 [openapi.yaml](yongol/cli/api/openapi.yaml)에 있다. 읽기만 하고, 자체 로그인과 WebSocket은 없다.

### 신뢰 경계

로그인과 "MDMan을 쓸 수 있는 사람인가"는 통문이 확인한다. MDMan은 통문이 요청마다 넣는 `X-Tongmun-Email` 하나만 신원으로 믿고, 문서마다 그 사람에게 허용했는지 확인한다. **보낸 쪽이 정말 통문인지는 스스로 확인하지 못한다. 통문 말고 다른 것이 닿으면 누구로든 꾸며 그 사람의 문서를 읽을 수 있다.**

- `k8s/service.yaml`은 ClusterIP라 노드의 포트를 열지 않는다. NodePort, LoadBalancer, Ingress로 바꾸지 않는다.
- `k8s/networkpolicy.yaml`은 `tongmun` 네임스페이스의 통문 파드(`app.kubernetes.io/name: tongmun`)만 들인다. **네트워크 플러그인이 지원할 때만 듣고, 아니면 오류 없이 무시된다.** k3s는 기본으로 지원하고, EKS의 VPC CNI는 켜야 한다.
- 정책으로도 막지 못하는 쪽이 있다. MDMan 파드가 도는 노드의 프로세스, `kubectl port-forward`를 할 수 있는 사람, `tongmun` 네임스페이스에 파드를 만들 수 있는 사람이다. 모두 믿을 수 있어야 한다.
- HTTPS는 브라우저와 통문 사이까지다. 통문과 MDMan 사이는 ClusterIP로 가는 암호화하지 않은 HTTP다. 클러스터의 망을 믿을 수 없으면 쓰지 않는다.
- 로그아웃한 뒤 남지 않도록 응답에 `Cache-Control: no-store`를 붙인다. 원문의 HTML과 스크립트는 글자로만 보이고, 그림은 받아 오지 않고 설명만 보인다.
- 찾은 말과 연 문서의 경로는 요청 주소의 쿼리에 실린다. **통문 방식(`backend.auth.type: tongmun`)의 접속 로그에서 쿼리를 빼는 새 용골로 생성해야 한다.** 쿼리를 빼지 않는 생성기로 만든 서버는 파드의 로그에 둘 다 남긴다.

### 문서마다 읽을 사람 정하기

허용은 PostgreSQL의 `mdman.grants` 표에만 있다. 한 줄이 "이 문서를 이 사람이 읽어도 된다"이다. **줄이 없으면 아무도 읽지 못한다.** 허용하지 않은 문서는 없는 문서와 똑같이 보인다. 구글 드라이브의 공유 설정은 따라오지 않고, 폴더 단위의 허용은 없다. 새로 들어온 문서도 줄을 넣기 전에는 보이지 않는다.

| 열 | 값 |
|---|---|
| `source` | `drive`(드라이브에서 변환한 것) 또는 `git`(그 밖의 것) |
| `origin` | `drive`는 드라이브의 파일 ID, `git`은 저장소 안의 경로(`.md`까지) |
| `email` | 통문에 로그인하는 구글 계정. 소문자로 적는다 |

관리 화면이나 API는 없다. 클러스터 관리자가 SQL로 고친다. 표는 이 판을 처음 띄울 때 생긴다.

```sh
kubectl -n postgres exec -it postgres-0 -- psql -U postgres -d mdman
```

```sql
-- 문서의 source와 origin 찾기
SELECT source, origin, path FROM mdman.documents WHERE state = 'ready' ORDER BY path;
-- 허용
INSERT INTO mdman.grants(source, origin, email) VALUES ('git', 'notes/plan.md', 'one@example.org') ON CONFLICT DO NOTHING;
-- 거두기
DELETE FROM mdman.grants WHERE source = 'git' AND origin = 'notes/plan.md' AND email = 'one@example.org';
```

고치면 다음 요청부터 듣는다. 이미 열어 둔 화면은 지워지지 않는다.

**문서를 지우거나 옮겨도 허용은 남는다.** 색인은 Git에 맞춰 지웠다 다시 만들 수 있어서 허용을 함께 지우지 않는다.

- **`git` 문서의 허용은 문서가 아니라 경로에 붙는다. 지운 경로에 다른 문서를 두면 예전에 허용받은 사람이 새 문서를 바로 읽는다.** 문서를 지우거나 옮길 때 옛 경로의 허용을 거두고, 경로를 다시 쓸 때는 새 문서를 넣기 전에 남은 허용을 확인한다.
- 옮긴 `git` 문서는 새 경로로 다시 허용해야 보인다.
- `drive` 문서는 파일 ID에 붙으므로 이름이나 폴더를 바꿔도 허용이 이어진다. 같은 파일의 내용을 바꿔도 이어진다.
- 허용은 Git에 없다. DB를 잃으면 허용도 사라지고 아무도 읽지 못한다.

```sql
-- 경로를 다시 쓰기 전에 남은 허용 보기
SELECT email FROM mdman.grants WHERE source = 'git' AND origin = 'notes/plan.md';
-- 지금 읽을 문서가 없는 허용. 색인을 다시 만드는 중이거나 변환에 실패한 문서도 나오므로 확인한 뒤 지운다
SELECT g.* FROM mdman.grants g WHERE NOT EXISTS (
  SELECT 1 FROM mdman.documents d WHERE d.source = g.source AND d.origin = g.origin AND d.state = 'ready');
```

## Kubernetes에 올리기

매니페스트(`k8s/`)는 표준 자원만 쓴다. 비밀 값은 매니페스트에 없고 아래 Secret에만 둔다. 명령은 저장소 루트에서 실행한다. [위의 세 기능](#지금-되는-것과-안-되는-것)을 갖춘 용골과 Go 1.27이 필요하다.

1. 커밋한 상태에서 이미지를 만들고, 커밋을 이름표로 붙여 클러스터가 받을 수 있는 저장소에 올린다. 이미 쓴 이름표(`0.0.1` 등)는 덮어쓰지 않는다.

```sh
yongl gen yongol artifacts
(cd artifacts/backend && go test ./... && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o mdman ./cmd/mdman)
tag=$(git rev-parse --short=12 HEAD)
docker build -t "localhost:30500/mdman:$tag" .
docker push "localhost:30500/mdman:$tag"
```

`docker push`의 마지막 줄에 나온 `digest: sha256:…`를 `k8s/kustomization.yaml`의 `images`에 적는다. `newTag` 줄을 `digest: sha256:<64자>`로 바꾼다. 다른 저장소를 쓰면 `newName`도 바꾼다. **바꾸지 않으면 새로 만든 이미지가 뜨지 않는다.** 이름표가 같으면 `apply`가 파드를 바꾸지 않고, 파드가 다시 떠도 노드에 남은 옛 `0.0.1`을 쓴다. 까닭은 [통문 README의 "이미지 만들기와 고정"](https://github.com/tongmun/tongmun#이미지-만들기와-고정)에 있다.

2. `kubectl apply -f k8s/namespace.yaml`을 실행하고, [통문 저장소의 공용 PostgreSQL 안내](https://github.com/tongmun/tongmun/blob/main/k8s/postgres/README.md)를 `NAME=mdman`으로 따라 데이터베이스, 계정, Secret `mdman-db`를 만든다.
3. 나머지 Secret을 만든다.

| Secret | 키 | 없으면 |
|---|---|---|
| `mdman-tongmun` | [MsgMan 연결](#msgman에-직접-연결하기). `url`(MsgMan의 주소. 예: `wss://msgman.msgman.svc:8443/ws`), `instance`(승인된 이름), `ca.crt`(MsgMan 서버의 CA), `tls.crt`, `tls.key`(클라이언트 인증서와 키) | 결과를 알리지 않는다. 다른 일은 그대로 한다 |
| `mdman-git` | `url`(PushMan의 저장소. 예: `ssh://git@pushman.pushman.svc:2222/docs.git`), `ssh-privatekey`(PushMan에 등록한 키), `known_hosts`(PushMan의 호스트 키) | 푸시하지 않고 MDMan의 디스크에만 보관한다. 허용한 문서는 웹에서 읽을 수 있다 |
| `mdman-drive` | `credentials.json`(볼 폴더만 공유한 서비스 계정의 키), `folder_id` | 드라이브를 확인하지 않는다 |

4. MsgMan에 알리려면 먼저 인스턴스에 발행 주제 `<인스턴스>.result`, `<인스턴스>.status`와 구독 주제 `<인스턴스>.status.requested`를 승인한다. 요청한 주제 하나라도 승인 범위를 벗어나면 MsgMan이 등록을 통째로 거절한다. [수동 승인](https://github.com/tongmun/tongmun#승인과-철회)과 [TRMan 관리](#연결-수명과-승인)는 구분한다.

5. 올린다. 통문만 들이는 정책을 파드보다 먼저 둔다. 첫 시안이 떠 있으면 [아래](#첫-시안에서-올리기)를 먼저 읽는다.

```sh
kubectl diff -k k8s
kubectl -n mdman apply -f k8s/networkpolicy.yaml
kubectl apply -k k8s
kubectl -n mdman rollout status deployment/mdman
kubectl -n mdman get pods -l app.kubernetes.io/name=mdman -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.spec.containers[0].image}{"\n"}{end}'
```

`diff`와 마지막 줄에 1에서 적은 다이제스트가 보여야 한다.

6. 다른 파드가 닿지 못하는지 확인한다. **시간 초과나 접속 거절로 실패해야 한다.** `{"status":"ok"}`가 나오면 정책이 듣지 않는 것이니 아래로 넘어가지 않는다.

```sh
kubectl -n default run mdman-check --rm -it --restart=Never --image=busybox:1.37 -- wget -T 5 -qO- http://mdman.mdman.svc:8080/health
```

7. [읽을 사람을 정한다](#문서마다-읽을-사람-정하기).
8. 통문의 `TONGMUN_SERVICES`에 MDMan을 더한다. 이름은 `mdman`이어야 한다. `emails`는 MDMan을 열 수 있는 사람이고, 문서를 읽으려면 7의 허용도 있어야 한다. 등록하는 법은 [통문 README의 "브라우저와 서비스 권한"](https://github.com/tongmun/tongmun#브라우저와-서비스-권한)에 있다.

```json
{"name":"mdman","title":"MDMan","group":"MAN","origin":"http://mdman.mdman.svc:8080","emails":["one@example.org"]}
```

### MsgMan에 직접 연결하기

Secret `mdman-tongmun`과 `TONGMUN_CLIENT_*`는 공용 통문 클라이언트가 정한 이름을 그대로 쓴 것이다. 값은 모두 MsgMan의 것을 넣는다.

- `url`은 `wss://<이름>:<포트>/ws` 꼴이다. 위의 주소는 예시이고, 다른 환경에서는 그곳의 MsgMan 주소로 바꾼다.
- 주소의 이름이 MsgMan 서버 인증서의 DNS SAN에 있어야 하고, 그 인증서를 `ca.crt`로 검증할 수 있어야 한다.
- 클라이언트 인증서는 `clientAuth` 용도이고 URI SAN이 하나여야 하며, 그 값이 승인의 `cert_uri`와 같아야 한다. 통문이 MsgMan에 쓰는 위임 전용 인증서를 넣지 않는다.
- **평문 `ws`와 통문의 Service 주소(`tongmun.tongmun.svc` 등)로는 접속하지 않는다.** 로그에 까닭을 한 줄 남기고 결과를 버린다. 통문을 가리키는 IP, 노드 포트(30843), 다른 이름은 알아보지 못하므로 넣지 않는다.

통문에 발행하던 판에서 올릴 때는 Secret의 `url`과 `ca.crt`를 MsgMan의 것으로 함께 바꾼 뒤 새 판을 올린다. 클라이언트 인증서는 MsgMan이 믿는 CA가 발급한 것이면 그대로 쓴다. 이미 새 판이 떠 있으면 파드를 다시 띄워야 바뀐 `url`을 읽는다.

```sh
kubectl -n mdman rollout restart deployment/mdman
```

### 연결 수명과 승인

[원본 확인](yongol/cli/custom/pkg/library/library.go)에서 변환·대기·실패·삭제 등 집계에 변화가 있을 때 [발행 코드](yongol/cli/custom/pkg/service/serve.go)가 세션을 한 번 열어 결과를 알리고 곧바로 닫는다. 종료할 때 마지막 전송을 최대 3초 기다린다. **자동 재연결과 미전송 결과 재발행은 없다.** 다음 변경이 생기면 새 결과로 다시 연결한다. 연결 실패가 문서 변환과 보관을 멈추지는 않는다.

필수 구독은 `<인스턴스>.status.requested` 하나다. 승인된 상태 요청을 추가로 거르지 않으므로 등록할 때 선택 항목인 `subscription_rules`를 생략한다. 기존 등록에 조건이 남아 있으면 MsgMan은 생략한 재등록을 거절한다. 이 클라이언트는 기존 조건을 지우지 않는다.

상태 요청은 세션이 살아 있는 동안에만 처리할 수 있다. [공용 클라이언트 v0.2.0](yongol/cli/custom/go.mod)의 상태 응답은 요청 ID를 본문에 담고 `reply_to`에 요청의 `publisher`와 `id`를 붙여 `<인스턴스>.status`로 발행한다. 원요청자도 해당 주제의 승인된 구독자여야 답을 받는다. MsgMan이 회신을 거절해도 다른 구독자에게 전역 보고로 다시 보내지 않는다.

MsgMan은 승인 범위 안에서 일부 주제만 등록할 수 있다. [TRMan의 연결 확인](https://github.com/tongmun/msgman#trman-승인과-연결-확인)은 해당 승인 세대의 직접 연결과 발행·구독 주제 전체의 일치를 요구한다. TRMan에서 이름이 `mdman`이면 신원은 `spiffe://tongmun.com/ns/mdman/sa/mdman`이다. 관리 대상 목록은 권한 상한만 정하고, 실제 부여는 관리자 승인을 거친다. TRMan은 기존 수동 등록을 자동 인수하지 않는다. MDMan의 짧은 세션으로는 상시 연결을 유지하지 못하므로 웹이 정상이어도 TRMan의 준비 상태가 계속 참이 되지는 않는다.

현재 배포 기준은 이 저장소의 [Deployment](k8s/deployment.yaml)다. TRMan의 공통 배포 설정만으로는 PostgreSQL 접속 정보와 드라이브·Git 연결, 웹 Service와 접근 정책을 구성하지 못한다. 이 저장소에는 별도 AsyncAPI 명세가 없다. 합성 서버로 직접 연결과 인증서 거부를 검증했으며 실제 MsgMan과 TRMan을 통한 설치·승인 전환은 검증하지 않았다.

### 첫 시안에서 올리기

자체 HTTPS 문(NodePort 30844)이 있던 첫 시안이 떠 있는 클러스터에만 필요하다. 통문과 PushMan도 새 판으로 올리면 그 둘을 먼저 올린다.

1. 되돌릴 때 쓸 지금 이미지의 다이제스트를 적어 둔다.

```sh
kubectl -n mdman get pods -l app.kubernetes.io/name=mdman -o jsonpath='{.items[*].status.containerStatuses[0].imageID}{"\n"}'
```

2. `mdman-git`을 다시 만든다. 키가 `url`·`username`·`password`에서 `url`·`ssh-privatekey`·`known_hosts`로 바뀌었다. 옛것을 그대로 두면 푸시하지 않고 디스크에만 보관한다. `mdman-tongmun`은 [값을 MsgMan의 것으로 바꾼다](#msgman에-직접-연결하기). 나머지 Secret은 그대로 쓴다.
3. 위 순서대로 올린다. 정책을 넣는 순간부터 30844로는 새로 접속하지 못한다. 디스크를 한 파드만 붙잡으므로 옛 파드가 내려간 뒤 새 파드가 뜬다. 옛 색인에서 새 저장소에 없는 문서의 기록은 지워지고, 드라이브의 원본은 다시 변환한다.
4. **30844가 닫혔는지 본다.** 새 Service는 옛것과 이름이 같아서 지우지 않아도 `apply`가 NodePort를 ClusterIP로 바꾼다. 종류가 `ClusterIP`, 포트가 `8080/TCP` 하나여야 한다. `NodePort`나 `30844`가 보이면 통문에 등록하지 않는다.

```sh
kubectl -n mdman get service mdman
```

5. 되돌릴 일이 없어지면 첫 시안만 쓰던 Secret `mdman-tls`와 `mdman-read`도 지운다. 지운 값은 되찾을 수 없다.

```sh
kubectl -n mdman delete secret mdman-tls mdman-read
```

**첫 시안으로 되돌리기.** 통문의 `TONGMUN_SERVICES`에서 MDMan을 먼저 뺀다. 그다음 아래를 **차례대로** 한다. 새 파드가 떠 있는 동안 정책을 지우거나 Service를 NodePort로 바꾸면, 신원을 꾸민 요청이 새 파드에 닿는다. 첫 시안이 다 뜬 것을 이미지로 확인한 뒤에만 정책을 지운다.

```sh
kubectl -n mdman rollout undo deployment/mdman
kubectl -n mdman rollout status deployment/mdman
kubectl -n mdman get pods -l app.kubernetes.io/name=mdman -o jsonpath='{.items[*].status.containerStatuses[0].imageID}{"\n"}'
```

마지막 줄이 1에서 적은 다이제스트 하나뿐이면 이어서 한다.

```sh
git show eb6b286:k8s/service.yaml | kubectl -n mdman apply -f -
kubectl -n mdman delete networkpolicy mdman
```

새 판을 여러 번 올렸으면 `kubectl -n mdman rollout history deployment/mdman`에서 첫 시안의 번호를 찾아 `--to-revision`으로 준다. `mdman-tls`와 `mdman-read`가 남아 있어야 뜬다. 색인은 첫 시안이 자기 디스크 폴더에 맞춰 다시 만들고, `mdman.grants`는 쓰지 않은 채 남는다. `mdman-git`을 새 키로 바꿨으면 첫 시안은 Git 원격을 읽지 못한다. 다시 새 판으로 올릴 때도 정책부터 넣는다.

### 다음 판으로 올리기와 되돌리기

이미지를 새로 만들어 `digest`를 바꾸고 다시 올린다. 되돌리려면 `digest`를 앞 값으로 되돌려 올린다. 급하면 `kubectl -n mdman rollout undo deployment/mdman`으로 클러스터만 먼저 되돌린다. 파일까지 되돌리지 않으면 다음 `apply` 때 새 판이 다시 뜬다.

웹 열람이 없던 판으로 되돌려도 Service와 정책은 그대로 둔다. 그 판은 포트를 열지 않으므로 통문의 MDMan 화면만 열리지 않는다. `mdman.grants`도 남으므로, 그사이 문서를 지우거나 옮겼으면 다시 올리기 전에 허용을 확인한다.

### 설정

| 환경변수 | 쓰임 |
|---|---|
| `MDMAN_DATA` | 문서를 보관하는 폴더. 고정 디스크여야 한다. 기본 `/data` |
| `MDMAN_INTERVAL` | 드라이브 확인과 밀린 푸시의 간격. 기본 `5m`, 10초 이상 |
| `MDMAN_GIT_DIR`, `MDMAN_DRIVE_DIR` | Secret `mdman-git`, `mdman-drive`를 붙인 폴더 |
| `PGHOST`, `PGPORT`, `PGUSER`, `PGDATABASE`, `PGPASSFILE` | 색인과 상태를 둘 PostgreSQL |
| `TONGMUN_CLIENT_URL`, `TONGMUN_CLIENT_INSTANCE`, `TONGMUN_CLIENT_CA_FILE`, `TONGMUN_CLIENT_CERT_FILE`, `TONGMUN_CLIENT_KEY_FILE` | [MsgMan 연결](#msgman에-직접-연결하기). `TONGMUN_CLIENT_URL`이 없으면 접속하지 않는다 |
| `XDG_CACHE_HOME` | 공용 통문 클라이언트가 잠금 파일을 둘 폴더. 쓸 수 있어야 한다 |

### 운영에서 알아 둘 것

- MsgMan에 보내는 결과는 [확인 건별로 한 번만 발행한다](#연결-수명과-승인).
- PushMan에 닿지 않으면 디스크에 보관하고 다음 확인 때 다시 푸시한다.
- 큰 원본을 변환하면 메모리를 많이 쓴다. 보통의 HTML은 35MB를 넘으면 상한 512Mi에 걸려 파드가 죽을 수 있다. `GOMEMLIMIT`(400MiB)은 쓰레기 수집을 서두르게 할 뿐, 꼭 필요한 메모리까지 줄이지는 못한다.
- 저장소가 깨져 열리지 않으면 `/data/repo.broken-<숫자>`로 옮기고 origin에서 다시 받으며, 로그에 한 줄 남긴다. 푸시하지 못한 문서가 그 안에만 있을 수 있어 자동으로 지우지 않는다. 거절된 원문이 남아 있을 수 있으므로 확인한 뒤 사람이 지운다.
- 옮겨 둔 저장소는 볼륨(`mdman-data`)을 붙인 임시 파드에서 본다(MDMan 이미지에는 셸과 Git이 없다). 보내지 못한 문서의 목록은 `git -c safe.directory='*' --git-dir=/data/repo.broken-<숫자> diff --name-status refs/mdman/origin main`, 내용은 `git -c safe.directory='*' --git-dir=/data/repo.broken-<숫자> show 'main:<경로>'`로 본다.
- 파드는 하나만 돈다. 새 판으로 바꾸는 동안에는 웹 열람이 잠깐 끊긴다. 준비 확인(`/health`)은 서버가 떴는지만 본다. 변환과 푸시의 상태는 로그와 PostgreSQL의 `mdman.documents`, `mdman.sources` 표로 본다.

## 명세 위치

| 경로 | 내용 |
|---|---|
| `yongol/cli/api/opencli.yaml`, `yongol/cli/features.yaml` | 명령(`mdman serve`)과 기능 |
| `yongol/cli/api/openapi.yaml`, `yongol/cli/services/web/` | 웹 열람의 계약과 업무 |
| `yongol/cli/services/policy/` | 변환과 보관 정책 |
| `yongol/cli/custom/pkg/service/` | 보관소를 띄우고 결과를 MsgMan에 직접 알리기 |
| `yongol/cli/custom/pkg/web/` | 읽기 화면, 신원 확인, Markdown을 안전한 HTML로 바꾸기 |
| `yongol/cli/custom/pkg/library/` | 문서 보관과 푸시, 드라이브 변환, 허용한 문서의 읽기와 찾기, 보고 |
| `yongol/cli/custom/go.mod` | 직접 의존성의 버전 |

## 라이선스

MDMan의 명세와 구현은 [MITNC-1.1 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다.
