FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY hub ./hub
RUN CGO_ENABLED=0 go build -o /out/hub ./cmd/hub

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata && rm -rf /var/lib/apt/lists/* \
 && useradd --uid 10001 --create-home studio && mkdir /data && chown studio:studio /data
WORKDIR /app
COPY --from=build /out/hub /app/hub
ENV DATA=/data
USER studio
EXPOSE 8787
CMD ["/app/hub"]
