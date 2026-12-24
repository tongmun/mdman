# MDMan 이미지 (linux/amd64).
# 빌드 문맥에 미리 빌드한 정적 실행 파일 artifacts/backend/mdman이 있어야 한다.
# 만드는 법은 README의 "Kubernetes에 올리기"에 있다.
FROM scratch
COPY artifacts/backend/mdman /mdman
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/mdman"]
CMD ["serve"]
