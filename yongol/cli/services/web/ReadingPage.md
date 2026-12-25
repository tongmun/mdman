# 읽기 화면

화면은 누구에게나 같은 문서다. 폴더와 문서의 정보는 화면이 `/api/mdman/` 아래에서 따로 받는다.

## tangdown:주제

- 이 문서는 `web` 의 `ReadingPage` 이다

## tangdown:참조

- `열람` 은 `consumer/pkg/web` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ReadingPage` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `열람`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. `열람`.`Page` 해서 {content: 맥락["page"]["content"], policy: 맥락["page"]["policy"]} 에 쓴다
  3. {name: "Content-Security-Policy", value: 맥락["page"]["policy"]} 로 `response`.`Header` 한다
  4. {content: 맥락["page"]["content"], filename: "mdman.html", content-type: "text/html; charset=utf-8", disposition: "inline"} 로 `response`.`File` 한다
