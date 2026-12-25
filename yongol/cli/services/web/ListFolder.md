# 폴더 보기

허용된 문서가 하나도 없는 폴더는 없는 폴더와 똑같이 404다. 이름도 알려 주지 않는다.

## tangdown:주제

- 이 문서는 `web` 의 `ListFolder` 이다

## tangdown:참조

- `열람` 은 `consumer/pkg/web` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ListFolder` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `열람`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. {email: 맥락["reader"]["email"], path: 맥락["query"]["path"]} 로 `열람`.`Folder` 해서 {path: 맥락["folder"]["path"], folders: 맥락["folder"]["folders"], documents: 맥락["folder"]["documents"]} 에 쓴다
  3. {path: 맥락["folder"]["path"], folders: 맥락["folder"]["folders"], documents: 맥락["folder"]["documents"]} 로 `response`.`JSON` 한다
