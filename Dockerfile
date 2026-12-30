# syntax=docker/dockerfile:1

FROM golang:1.27.5-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/payment-mock-service ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app

COPY --from=builder /out/payment-mock-service /app/payment-mock-service

ENV PORT=8081
EXPOSE 8081

USER nonroot:nonroot
ENTRYPOINT ["/app/payment-mock-service"]
