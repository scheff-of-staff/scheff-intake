VERSION ?= 0.2.0
IMAGE   ?= ghcr.io/scheff-of-staff/scheff-intake

.PHONY: build test vet check parity auth image release ship pii-scan

build:
	go build -trimpath -ldflags="-X main.version=$(VERSION)" -o bin/scheff-intake ./cmd/scheff-intake

test:
	go test ./...

vet:
	go vet ./...

check: vet test

# One-time Gmail consent, on a machine with a browser:
#   make auth CLIENT=~/Downloads/client_secret_….json
# Prints the refresh token on stdout; store it as a secret.
CLIENT ?=
auth: build
	./bin/scheff-intake auth -client "$(CLIENT)"

# Local single-arch image.
image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) .

# Registry-free deploy: build an image for the server's platform and
# stream it over SSH into the server's Docker. No registry, no tokens.
# HOST is the server's SSH name: pass it (`make ship HOST=myserver`) or
# set it once in the gitignored local.mk (`HOST = myserver`).
PLATFORM ?= linux/amd64
-include local.mk
# Multi-arch image to the registry (needs `docker login ghcr.io`).
# ghcr reads the repo link and description of a multi-arch image from
# its index, so they go there as annotations as well as image labels.
SOURCE_URL ?= $(subst ghcr.io/,https://github.com/,$(IMAGE))
# `make release` pushes; the release workflow's dry run sets it empty.
RELEASE_OUTPUT ?= --push
release:
	docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=$(VERSION) \
		--annotation "index:org.opencontainers.image.source=$(SOURCE_URL)" \
		--annotation "index:org.opencontainers.image.description=Inbound mail gateway for Scheff of Staff" \
		--annotation "index:org.opencontainers.image.licenses=Apache-2.0" \
		-t $(IMAGE):$(VERSION) -t $(IMAGE):latest $(RELEASE_OUTPUT) .

ship:
	@test -n "$(HOST)" || { echo "set HOST: make ship HOST=<server>, or HOST = <server> in local.mk"; exit 2; }
	docker buildx build --platform $(PLATFORM) --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) --load .
	docker save $(IMAGE):$(VERSION) | gzip | ssh $(HOST) 'gunzip | docker load'

# Regenerate the handler parity goldens from the n8n workflows the
# handlers replace (needs node and a scheffofstaff checkout). Once those
# workflows are retired, take them from history:
#   make parity WORKFLOWS_REF=<commit before the retirement>
SCHEFF ?= ../scheffofstaff
WORKFLOWS_REF ?=
parity:
ifneq ($(WORKFLOWS_REF),)
	mkdir -p bin/parity-workflows
	git -C $(SCHEFF) archive $(WORKFLOWS_REF) workflows | tar -x -C bin/parity-workflows
	node internal/handler/testdata/parity/gen.js bin/parity-workflows/workflows internal/handler/testdata/parity
else
	node internal/handler/testdata/parity/gen.js $(SCHEFF)/workflows internal/handler/testdata/parity
endif

# Personal-data scan (patterns in the gitignored .pii-patterns, or
# $PII_PATTERNS in CI). Prints file and line numbers, never the match.
pii-scan:
	python3 scripts/pii_scan.py --summary
