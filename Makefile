VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE   ?= ghcr.io/abjelosevic88/pocket-homelab-photos
LDFLAGS  = -s -w -X main.version=$(VERSION)
IMMICH_URL ?= http://localhost:2283

.PHONY: all web build run dev test test-native test-ml ml-image e2e lint docker docker-multiarch backup clean help

all: web build

web:                       ## build the React UI into web/dist
	cd web && npm ci --no-audit --no-fund && npm run build

build:                     ## build the Go binary (embeds web/dist)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o pocket-photos ./cmd/pocket-photos

run: build                 ## run locally against IMMICH_URL with no login
	DATA_DIR=./data AUTH_MODE=none LOG_LEVEL=debug IMMICH_URL=$(IMMICH_URL) ./pocket-photos

dev:                       ## backend on :8080 + vite dev server on :5173 with hot reload
	@echo "Starting API on :8080 and Vite on :5173 (open http://localhost:5173)"
	@(DATA_DIR=./data AUTH_MODE=none LOG_LEVEL=debug IMMICH_URL=$(IMMICH_URL) go run ./cmd/pocket-photos &) && cd web && npm run dev

test:                      ## run Go tests and type-check the UI
	go vet ./... && go test ./...
	cd web && npx tsc --noEmit

test-native:               ## the Pocket library's tests with libvips, exiftool and ffmpeg (as in the image)
	docker run --rm -v $(CURDIR):/src -v $(HOME)/go/pkg/mod:/go/pkg/mod -w /src golang:1.26-alpine sh -c \
	  'apk add -q --no-cache vips-tools vips-heif exiftool libraw-tools ffmpeg x265 >/dev/null && mkdir -p web/dist && go test -count=1 ./internal/library/native/ ./internal/geonames/ ./internal/server/ -run "Native|Picture|Live|Inbox|Watch|Backup|Upload|Cut|Same|Trash|Suite|Lookup" -v 2>&1 | grep -E "^(\s*---|ok|FAIL|PASS|\s+\w+\.go:)"'

ml-image:                  ## build the ML add-on's image (ml/, the "ml" compose profile)
	docker build -t $(IMAGE)-ml:latest ml

# The ML add-on on real photos (docs/ml.md): PPML_URL = a running add-on, PPML_SET = a faces.tsv
# exported from an Immich library (asset, preview path, person, x1, y1, x2, y2), PPML_ROOT = Immich's /data.
test-ml:                   ## new faces land on the people moved in (needs PPML_URL, PPML_SET, PPML_ROOT)
	docker run --rm --network host -v $(CURDIR):/src -v $(HOME)/go/pkg/mod:/go/pkg/mod -v $(dir $(abspath $(PPML_SET))):/set:ro -v $(PPML_ROOT):/photos:ro -w /src \
	  -e PPML_URL=$(PPML_URL) -e PPML_SET=/set/$(notdir $(PPML_SET)) -e PPML_ROOT=/photos golang:1.26-alpine sh -c \
	  'apk add -q --no-cache vips-tools vips-heif exiftool >/dev/null && mkdir -p web/dist && go test -tags mlreal -count=1 -timeout 30m ./internal/library/native/ -run TestRealFaces -v 2>&1 | grep -v "^=== "'

e2e:                       ## browser suite + README screenshots against the fixture library (see docs/screenshots)
	@(cd web && npm run preview -- --host 127.0.0.1 --port 18194 > /dev/null 2>&1 &) && sleep 2 && node scripts/e2e.mjs

lint:
	gofmt -l . && go vet ./...

docker:                    ## build the container image for the local platform
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

docker-multiarch:          ## build & push amd64 + arm64 (needs buildx)
	docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest --push .

backup:                    ## snapshot the local database
	./pocket-photos backup

clean:
	rm -rf pocket-photos web/dist web/node_modules dist

help:
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'
