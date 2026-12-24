# 변환 판정

드라이브의 원본 하나를 어떻게 다룰지 판정한다. LLM을 쓰지 않는다.

`record`는 색인에 남아 있는 그 원본의 기록이다.

- `record.known`: 기록이 있는지
- `record.same`: 기록한 지문(내용 해시, 고친 시각, 크기)이 지금 원본과 같은지
- `record.retry`: 지난번에 원본을 받지 못해 다시 받기로 해 둔 것인지

`source`는 원본이다.

- `source.ext`: 이름의 확장자. 소문자이고 점으로 시작한다. 구글 문서·스프레드시트·프레젠테이션은 이름과 상관없이 빈 문자열이다
- `source.mime`: 드라이브가 알려 준 종류

`result`는 변환한 결과다.

- `result.chars`: 공백을 뺀 글자 수

판정 순서는 다음과 같다. `다시 변환`이 아니면 그대로 둔다. `OCR 대기 원본`이면 받지 않고 "OCR 대기"로 적는다. `그대로 둘 Markdown`이면 받아서 그대로 둔다. `글자 추출 대상`이면 받아서(구글 문서는 내보내서) 변환한다. 어느 것도 아니면 "지원하지 않는 형식"으로 적는다. 변환한 뒤 `글자 없는 스캔본`이면 "OCR 대기"로, `빈 변환`이면 "빈 문서"로 적는다.

"여럿 중 하나라도"는 `후보`를 `해당 없음`이 막고, 조건 하나가 성립하면 그 막음을 푸는 꼴로 적었다.

한글(`.hwp`, `.hwpx`)은 변환기가 없어서 `글자 추출 대상`에 넣지 않았다.

## tangdown:주제

- 이 문서는 `policy` 의 `Conversion` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `후보` 는 {value: true} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `해당 없음` 은 {value: false} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `기록 없음` 은 {value: 맥락["record"]["known"]} 을 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `지문 다름` 은 {value: 맥락["record"]["same"]} 을 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `다시 받기로 함` 은 {value: 맥락["record"]["retry"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `그림 파일` 은 {value: 맥락["source"]["ext"], list: ".png,.jpg,.jpeg,.jfif,.gif,.bmp,.tif,.tiff,.webp,.heic"} 을 기준으로 하는 `비교`.`IsIn` 쓰는 규칙이다
- `Markdown 파일` 은 {value: 맥락["source"]["ext"], list: ".md,.markdown"} 을 기준으로 하는 `비교`.`IsIn` 쓰는 규칙이다
- `구글 글 문서` 는 {value: 맥락["source"]["mime"], target: "application/vnd.google-apps.document"} 를 기준으로 하는 `비교`.`Equals` 쓰는 규칙이다
- `구글 표와 발표 자료` 는 {value: 맥락["source"]["mime"], list: "application/vnd.google-apps.spreadsheet,application/vnd.google-apps.presentation"} 를 기준으로 하는 `비교`.`IsIn` 쓰는 규칙이다
- `글자 있는 형식` 은 {value: 맥락["source"]["ext"], list: ".pdf,.docx,.xlsx,.pptx,.html,.htm,.csv,.doc,.ppt,.xls,.tsv,.txt,.eml,.msg,.mbox,.odt,.ods,.odp,.rtf"} 을 기준으로 하는 `비교`.`IsIn` 쓰는 규칙이다
- `PDF` 는 {value: 맥락["source"]["ext"], target: ".pdf"} 를 기준으로 하는 `비교`.`Equals` 쓰는 규칙이다
- `글자 있음` 은 {value: 맥락["result"]["chars"], target: 0} 을 기준으로 하는 `비교`.`IsGreaterThan` 쓰는 규칙이다
- `글자 없음` 은 {value: 맥락["result"]["chars"], target: 0} 을 기준으로 하는 `비교`.`Equals` 쓰는 규칙이다

## tangdown:사안

- `다시 변환` 의 경우에
  1. `후보` 는 일반 규칙이다
  2. `해당 없음` 은 예외 규칙이다
  3. `기록 없음` 은 예외 규칙이다
  4. `지문 다름` 은 예외 규칙이다
  5. `다시 받기로 함` 은 예외 규칙이다
  6. `해당 없음` 이면 `후보` 무효다
  7. `기록 없음` 이면 `해당 없음` 무효다
  8. `지문 다름` 이면 `해당 없음` 무효다
  9. `다시 받기로 함` 이면 `해당 없음` 무효다
- `OCR 대기 원본` 의 경우에
  1. `그림 파일` 은 일반 규칙이다
- `그대로 둘 Markdown` 의 경우에
  1. `후보` 는 일반 규칙이다
  2. `해당 없음` 은 예외 규칙이다
  3. `Markdown 파일` 은 예외 규칙이다
  4. `구글 글 문서` 는 예외 규칙이다
  5. `해당 없음` 이면 `후보` 무효다
  6. `Markdown 파일` 이면 `해당 없음` 무효다
  7. `구글 글 문서` 이면 `해당 없음` 무효다
- `글자 추출 대상` 의 경우에
  1. `후보` 는 일반 규칙이다
  2. `해당 없음` 은 예외 규칙이다
  3. `글자 있는 형식` 은 예외 규칙이다
  4. `구글 표와 발표 자료` 는 예외 규칙이다
  5. `해당 없음` 이면 `후보` 무효다
  6. `글자 있는 형식` 이면 `해당 없음` 무효다
  7. `구글 표와 발표 자료` 이면 `해당 없음` 무효다
- `글자 없는 스캔본` 의 경우에
  1. `PDF` 는 일반 규칙이다
  2. `글자 있음` 은 예외 규칙이다
  3. `글자 있음` 이면 `PDF` 무효다
- `빈 변환` 의 경우에
  1. `글자 없음` 은 일반 규칙이다
  2. `PDF` 는 예외 규칙이다
  3. `PDF` 이면 `글자 없음` 무효다
