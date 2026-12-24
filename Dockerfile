# SPDX-License-Identifier: AGPL-3.0-or-later

FROM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/mattcburns/shoal/internal/cli.Version=${VERSION}" \
    -o /out/shoal ./cmd/shoal

FROM alpine:3.25
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 -h /var/lib/shoal shoal \
    && mkdir -p /var/lib/shoal/live-image /var/lib/shoal/isos \
    && chown -R shoal:shoal /var/lib/shoal

COPY --from=builder /out/shoal /usr/local/bin/shoal

USER 10001:10001
WORKDIR /var/lib/shoal

ENV SHOAL_DATA_DIR=/var/lib/shoal \
    SHOAL_HTTP_ADDR=:8088 \
    SHOAL_ISO_DIR=/var/lib/shoal/isos

VOLUME ["/var/lib/shoal"]
EXPOSE 8088

ENTRYPOINT ["/usr/local/bin/shoal"]
CMD ["serve"]
