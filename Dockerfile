# syntax=docker/dockerfile:1
# Multi-stage: static binary on distroless, non-root. Configuration is
# environment-only at run time; nothing secret is baked in.

FROM golang:1.26.11-alpine AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/scheff-intake ./cmd/scheff-intake

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/scheff-intake /scheff-intake
ENV INTAKE_LISTEN=:8447 INTAKE_STATE=/data/state.json
EXPOSE 8447
USER nonroot:nonroot
ENTRYPOINT ["/scheff-intake"]
