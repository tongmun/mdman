# 검색

서버에 검색을 요청하고 받은 결과를 그대로 표준 출력에 쓴다.

## tangdown:주제

- 이 문서는 `app` 의 `Search` 이다

## tangdown:참조

- `서고` 는 `consumer/pkg/library` 에서 참조한다

## tangdown:업무

- `Search` 를 한다면
  1. {pattern: 맥락["request"]["pattern"], ignore-case: 맥락["request"]["ignore-case"], fixed: 맥락["request"]["fixed"], files: 맥락["request"]["files"], path: 맥락["request"]["path"]} 로 `서고`.`Search` 한다
