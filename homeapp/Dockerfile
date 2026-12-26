FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY homeapp ./homeapp
RUN CGO_ENABLED=0 go build -o /out/homeapp ./cmd/homeapp

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*
USER 10001:10001
WORKDIR /app
COPY --from=build /out/homeapp /app/homeapp
EXPOSE 8080
CMD ["/app/homeapp","api"]
