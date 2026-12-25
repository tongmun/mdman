# 문서 읽기

색인에 적힌 확정본만 보여 준다. 변환하는 동안에는 앞 확정본이 보인다. 허용되지 않은 문서는 없는 문서와 똑같이 404다.

## tangdown:주제

- 이 문서는 `web` 의 `ReadDocument` 이다

## tangdown:참조

- `열람` 은 `consumer/pkg/web` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ReadDocument` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `열람`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. {email: 맥락["reader"]["email"], path: 맥락["query"]["path"]} 로 `열람`.`Document` 해서 {name: 맥락["doc"]["name"], path: 맥락["doc"]["path"], updated-at: 맥락["doc"]["updated-at"], html: 맥락["doc"]["html"], truncated: 맥락["doc"]["truncated"]} 에 쓴다
  3. {name: 맥락["doc"]["name"], path: 맥락["doc"]["path"], updated-at: 맥락["doc"]["updated-at"], html: 맥락["doc"]["html"], truncated: 맥락["doc"]["truncated"]} 로 `response`.`JSON` 한다
