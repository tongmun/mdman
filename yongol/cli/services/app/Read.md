# 읽기

서버에 문서 하나를 요청하고 받은 내용을 그대로 표준 출력에 쓴다.

## tangdown:주제

- 이 문서는 `app` 의 `Read` 이다

## tangdown:참조

- `서고` 는 `consumer/pkg/library` 에서 참조한다

## tangdown:업무

- `Read` 를 한다면
  1. {path: 맥락["request"]["path"], lines: 맥락["request"]["lines"]} 로 `서고`.`Read` 한다
