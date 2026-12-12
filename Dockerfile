# syntax=docker/dockerfile:1
ARG GO_VERSION=1.27
FROM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Pure-Go SQLite driver, so no cgo is needed and the binary is static.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/stash .

FROM alpine:3.20
RUN adduser -D -u 10001 stash && mkdir /data && chown stash /data
USER stash
ENV STASH_ADDR=0.0.0.0:8080 STASH_DATA=/data
VOLUME /data
EXPOSE 8080
COPY --from=build /out/stash /usr/local/bin/stash
# Required at runtime: STASH_SECRET and STASH_PASSWORD (or STASH_PASSWORD_HASH).
ENTRYPOINT ["stash"]
