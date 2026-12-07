# Go backend of SnappyMail.
#
# `make` builds the binary, `make test` runs the verification shape required by
# SPEC.md (build + vet + test). `make diff-record` records the differential
# fixtures of Step 33 and `make diff-test` replays them against the Go binary.
#
# Revision R4 added the PHP side and the strict mode:
#
#   make diff-record      # Go recording only (offline, deterministic)
#   make diff-record-php  # also record the PHP column (php -S or PHP_URL=…)
#   make diff-test        # compare; records missing Go rows, tolerates no PHP
#   make diff-test-ci     # require the PHP column (SNAPPYMAIL_DIFF_STRICT=1)
#
# The mock IMAP/SMTP/Sieve/CalDAV endpoints the authenticated cases talk to are
# passed through SNAPPYMAIL_DIFF_{IMAP,SMTP,SIEVE,CALDAV}.

GO     ?= go
BINARY ?= go-backend
PKG    := ./...
FIXTURE := testdata/step33/fixtures.json

.PHONY: all build build-release test vet test-unit fmt clean \
	diff-record diff-record-php diff-test diff-test-ci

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

# Step 33 differential harness: record the Go golden responses. `-no-php` is the
# explicit offline opt-in; the fixture then has no PHP column.
diff-record:
	$(GO) run ./cmd/diffrecord -root .. -out $(FIXTURE) -no-php

# Record both backends. Uses PHP_URL when given, else starts `php -S` on a
# prepared install tree, and fails the run when PHP cannot be recorded.
diff-record-php:
	$(GO) run ./cmd/diffrecord -root .. -out $(FIXTURE) -require-php \
		$(if $(PHP_URL),-php $(PHP_URL),)

# Replay the recording. A missing Go row is recorded, so the first run after a
# case was added bootstraps it.
diff-test:
	$(GO) test ./internal/diffharness -run TestStep33Fixtures -count=1 -v

# CI: re-record with the PHP backend and then verify that every case has both
# columns (a deleted PHP block fails the run).
diff-test-ci: diff-record-php
	SNAPPYMAIL_DIFF_STRICT=1 $(GO) test ./internal/diffharness -run TestStep33Fixtures -count=1 -v

fmt:
	$(GO) fmt $(PKG)

clean:
	$(GO) clean
	rm -f $(BINARY)
