# Markdown을 모아 보관하고 보여 주기

`상주`는 보관소를 열어 원본 확인을 뒤에서 되풀이한다. 용골이 생성한 서버가 열람 요청을 받는다. 서버가 끝나면 하던 확인을 멈추고 보관소를 닫는다.

## tangdown:주제

- 이 문서는 `app` 의 `Serve` 이다

## tangdown:참조

- `상주` 은 `consumer/pkg/service` 에서 참조한다
- `서버` 는 `yongol/serve` 에서 참조한다

## tangdown:업무

- `Serve` 를 한다면
  1. `상주`.`Open` 한다
  2. `서버`.`Run` 한다
  3. `상주`.`Close` 한다
