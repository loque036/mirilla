FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /mirilla ./cmd/mirilla

FROM alexxit/go2rtc:1.11.0 AS go2rtc

FROM alpine:3.23
# The driver lets Intel graphics chips make recordings smaller.
RUN apk add --no-cache ffmpeg font-dejavu tini mesa-va-gallium $([ "$(apk --print-arch)" = x86_64 ] && echo intel-media-driver) && mkdir /data && chown 1000:1000 /data
COPY --from=build /mirilla /usr/local/bin/
COPY --from=go2rtc /usr/local/bin/go2rtc /usr/local/bin/
ENV MIRILLA_DATA=/data
USER 1000:1000
VOLUME /data
EXPOSE 8080 20005/udp
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1
ENTRYPOINT ["tini", "--", "mirilla"]
