FROM golang:1.26.11-alpine3.24 AS build
RUN apk add --no-cache build-base ffmpeg font-dejavu
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ENV CGO_ENABLED=1
RUN REQUIRE_FFMPEG=1 go test ./... && go build -trimpath -o /out/stickermoney ./cmd/stickermoney

FROM alpine:3.24
LABEL org.opencontainers.image.source="https://github.com/Brook-sys/stickerMoney"
LABEL org.opencontainers.image.description="Experimental StickerMoney sound sticker compatibility probe"
RUN apk add --no-cache ca-certificates ffmpeg font-dejavu \
    && addgroup -S -g 10001 sticker \
    && adduser -S -D -H -u 10001 -G sticker sticker \
    && mkdir -p -m 0700 /app/data \
    && chown sticker:sticker /app/data
WORKDIR /app
COPY --from=build /out/stickermoney /usr/local/bin/stickermoney
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/stickermoney"]
CMD ["serve"]
