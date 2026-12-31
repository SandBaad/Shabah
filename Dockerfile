FROM golang:1.27-alpine AS builder
WORKDIR /app
ARG TARGETARCH
ARG TARGETVARIANT
RUN apk --no-cache --update add build-base gcc wget unzip
COPY . .
ENV CGO_ENABLED=1
ENV CGO_CFLAGS="-D_LARGEFILE64_SOURCE"
RUN go build -ldflags "-w -s" -o build/x-ui main.go
RUN ./DockerInitFiles.sh "$TARGETARCH$TARGETVARIANT"
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-w -s" -o build/bin/reach-capture ./cmd/reach-capture \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-w -s" -o build/bin/reach-observer ./cmd/reach-observer

FROM alpine
LABEL org.opencontainers.image.authors="alireza7@gmail.com"
ENV TZ=Asia/Tehran
WORKDIR /app

RUN apk add --no-cache ca-certificates tzdata libcap nftables

COPY --from=builder /app/build/ /app/

VOLUME [ "/etc/shabah" ]
CMD [ "./x-ui" ]
