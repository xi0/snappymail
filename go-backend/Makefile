# Go backend of SnappyMail.
#
# `make` builds the binary, `make test` runs the verification shape required by
# SPEC.md (build + vet + test). `make diff-record` records the differential
# fixtures of Step 33 and `make diff-test` replays them against the Go binary.

GO     ?= go
BINARY ?= go-backend
PKG    := ./...
FIXTURE := testdata/step33/fixtures.json

.PHONY: all build build-release test vet test-unit fmt clean diff-record diff-record-php diff-test

all: build

build:
	$(GO) build -trimpath -o $(BINARY) .

# Release binaries are static and portable: no cgo (see SPEC.md).
build-release:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BINARY) .

# One step = one verification shape: build, vet and test everything.
test: vet
	$(GO) test $(PKG)

vet:
	$(GO) build $(PKG)
	$(GO) vet $(PKG)

test-unit:
	$(GO) test $(PKG)

# Step 33 differential harness: record the Go golden responses
# (`diff-record-php` also records the PHP backend, either via php -S or
# `PHP_URL=http://…`), then replay the Go binary against the recording.
diff-record:
	$(GO) run ./cmd/diffrecord -root .. -out $(FIXTURE) -no-php

diff-record-php:
	$(GO) run ./cmd/diffrecord -root .. -out $(FIXTURE) $(if $(PHP_URL),-php $(PHP_URL),)

diff-test:
	$(GO) test ./internal/diffharness -run TestStep33Fixtures -count=1 -v

fmt:
	$(GO) fmt $(PKG)

clean:
	$(GO) clean
	rm -f $(BINARY)
