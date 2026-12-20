FROM golang:1.24-alpine AS build
ARG TARGETARCH=amd64
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w' -o /out/egress-manager ./cmd/egress-manager
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o /out/egress-agent-linux-amd64 ./cmd/egress-agent
RUN CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o /out/egress-agent-linux-arm64 ./cmd/egress-agent

FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
    && addgroup -S egress \
    && adduser -S -D -H -G egress egress \
    && mkdir -p /var/lib/egress-manager \
    && chown egress:egress /var/lib/egress-manager
COPY --from=build /out/egress-manager /usr/local/bin/egress-manager
COPY --from=build /out/egress-agent-linux-amd64 /usr/local/share/egress/egress-agent-linux-amd64
COPY --from=build /out/egress-agent-linux-arm64 /usr/local/share/egress/egress-agent-linux-arm64
USER egress
ENV EGRESS_LISTEN=:8080 \
    EGRESS_PORT=8080 \
    EGRESS_DATA=/var/lib/egress-manager/state.json \
    EGRESS_AGENT_AMD64=/usr/local/share/egress/egress-agent-linux-amd64 \
    EGRESS_AGENT_ARM64=/usr/local/share/egress/egress-agent-linux-arm64
EXPOSE 8080
VOLUME ["/var/lib/egress-manager"]
ENTRYPOINT ["/usr/local/bin/egress-manager"]
