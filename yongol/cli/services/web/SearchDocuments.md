# 문서 찾기

허용된 문서만 훑는다. 허용되지 않은 문서는 건수나 잘림 표시에도 드러나지 않는다.

## tangdown:주제

- 이 문서는 `web` 의 `SearchDocuments` 이다

## tangdown:참조

- `열람` 은 `consumer/pkg/web` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `SearchDocuments` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `열람`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. {email: 맥락["reader"]["email"], q: 맥락["query"]["q"]} 로 `열람`.`Search` 해서 {documents: 맥락["found"]["documents"], truncated: 맥락["found"]["truncated"]} 에 쓴다
  3. {documents: 맥락["found"]["documents"], truncated: 맥락["found"]["truncated"]} 로 `response`.`JSON` 한다
