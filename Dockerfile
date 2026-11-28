# syntax=docker/dockerfile:1
# Multi-stage: static binary on distroless, non-root. Configuration is
# environment-only at run time; nothing secret is baked in.

FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/scheff-intake ./cmd/scheff-intake

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/scheff-of-staff/scheff-intake" \
      org.opencontainers.image.description="Inbound mail gateway for Scheff of Staff" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/scheff-intake /scheff-intake
ENV INTAKE_LISTEN=:8447 INTAKE_STATE=/data/state.json
EXPOSE 8447
USER nonroot:nonroot
ENTRYPOINT ["/scheff-intake"]
