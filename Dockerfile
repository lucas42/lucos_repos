FROM lucas42/lucos_navbar:2.3.2 AS navbar

FROM golang:1.27.5 AS builder

WORKDIR /go/src/lucos_repos

COPY go.mod go.sum ./
RUN go mod download

COPY conventions/ ./conventions/
COPY src/ ./src/
RUN go build -o lucos_repos ./src

FROM debian:trixie-slim
ARG VERSION
ENV VERSION=$VERSION

RUN apt-get update && apt-get install -y ca-certificates curl && rm -rf /var/lib/apt/lists/*

WORKDIR /app

RUN mkdir -p /data

COPY --from=builder /go/src/lucos_repos/lucos_repos .
COPY --from=navbar lucos_navbar.js .
COPY src/icon.png .

CMD ["./lucos_repos"]
