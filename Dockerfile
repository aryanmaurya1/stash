# syntax=docker/dockerfile:1
ARG GO_VERSION=1.27

FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run check && npm run build

FROM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
# Pure-Go SQLite driver, so no cgo is needed and the binary is static.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/stash .

FROM alpine:3.21
RUN adduser -D -u 10001 stash && mkdir /data && chown stash /data
USER stash
ENV STASH_ADDR=0.0.0.0:8080 STASH_DATA=/data
VOLUME /data
EXPOSE 8080
COPY --from=build /out/stash /usr/local/bin/stash
# Required at runtime: STASH_SECRET and STASH_PASSWORD (or STASH_PASSWORD_HASH).
ENTRYPOINT ["stash"]
