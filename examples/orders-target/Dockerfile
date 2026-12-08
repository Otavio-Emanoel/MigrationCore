FROM golang:1.26-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/orders-target ./cmd/server

FROM alpine:3.21
WORKDIR /app
COPY --from=builder /out/orders-target /app/orders-target
EXPOSE 8080
CMD ["/app/orders-target"]
