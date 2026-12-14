FROM golang:1.21-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/uwatch ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=builder /out/uwatch /usr/local/bin/uwatch
COPY config.example.yaml /app/config.example.yaml
VOLUME ["/app/data"]
EXPOSE 8088
ENTRYPOINT ["uwatch"]
CMD ["-config", "/app/config.yaml"]
