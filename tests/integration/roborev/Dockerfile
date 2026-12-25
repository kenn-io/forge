FROM golang:1.27.5 AS builder
ARG ROBOREV_REF=main
COPY . /src
WORKDIR /src
RUN git checkout ${ROBOREV_REF}
# "|" falls back to the source repo on any proxy error, including HTTP/2 stream resets mid-download.
ENV GOPROXY="https://proxy.golang.org|direct"
RUN go mod download
RUN GOPROXY=off go build -o /roborev ./cmd/roborev/
COPY --from=forge tests/integration/roborev/tcp-forward.go /tcp-forward.go
RUN go build -o /tcp-forward /tcp-forward.go

FROM gcr.io/distroless/base-debian13:nonroot@sha256:90ec1ffea069bc956aefca8e868eaf22db7126950e25fc63913c07a5c518ec75 AS base

FROM debian:trixie-slim@sha256:a29215f6a35e51e22adffa17f89e9d2ef06214e64a2bad10d765c46aea49f11f AS packages
ARG TARGETARCH
COPY --from=base /var/lib/dpkg/status.d /base/status.d
COPY --from=forge docker/unpack-packages.sh /usr/local/bin/
# Compose runs the container as the host user who owns the mounted database, so
# any user must be able to create SQLite's files beside it.
RUN unpack-packages.sh "$TARGETARCH" /base/status.d /runtime git \
    && install -d -m 1777 /runtime/data

FROM base
COPY --from=packages /runtime/ /
COPY --from=builder /roborev /usr/local/bin/roborev
COPY --from=builder /tcp-forward /usr/local/bin/tcp-forward
ENV HOME=/data ROBOREV_DATA_DIR=/data
USER 1000:1000

# The daemon enforces loopback-only bind addresses.
# Docker port mapping requires 0.0.0.0 inside the container.
# Workaround: bind daemon to 127.0.0.1:7374 and use a small Go proxy
# to relay 0.0.0.0:7373 -> 127.0.0.1:7374.
EXPOSE 7373
ENTRYPOINT ["tcp-forward", "roborev"]
