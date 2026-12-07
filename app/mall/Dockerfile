FROM --platform=$BUILDPLATFORM golang:1.26.3-alpine AS builder

RUN sed -i 's/dl-cdn.alpinelinux.org/mirrors.aliyun.com/g' /etc/apk/repositories && \
    apk add --no-cache git make

WORKDIR /src

ENV GOPROXY=https://goproxy.cn,direct

COPY go.mod go.sum ./
RUN go mod download

COPY api/ ./api/
COPY app/mall/ ./app/mall/
COPY pkg/ ./pkg/
COPY internal/ ./internal/

ARG TARGETOS
ARG TARGETARCH

# 编译二进制文件
RUN cd app/mall/cmd/mall && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags="-s -w" -o /bin/mall .

FROM alpine:3.21 AS runner

RUN sed -i 's/dl-cdn.alpinelinux.org/mirrors.aliyun.com/g' /etc/apk/repositories && \
    apk add --no-cache ca-certificates tzdata

WORKDIR /app

COPY --from=builder /bin/mall /app/mall

# The service only reads /data and writes /app/logs; it never needs root.
# It does not own its home or the binary directory. Configuration mounts must
# stay readable by this uid (deploy-test.sh ensures it).
RUN adduser -D -H -u 10001 -h /nonexistent -s /sbin/nologin mall && \
    mkdir -p /app/logs && chown mall:mall /app/logs

USER mall

EXPOSE 8000 9000
VOLUME /data/conf

CMD ["./mall", "-conf", "/data/conf"]
