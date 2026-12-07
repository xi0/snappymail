# Go backend of SnappyMail.
#
# `make` builds the binary and `make test` is the verification shape required by
# SPEC.md: build + vet + every package test, followed by the PHP column of the
# differential harness.
#
# The differential harness (Step 33) has two halves:
#
#   make diff-record      # record both columns into the committed fixture (offline: -no-php)
#   make diff-record-php  # record both columns, PHP included (php -S or PHP_URL=…)
#   make diff-test        # replay the committed fixture (the Go regression baseline)
#   make diff-test-php    # record into .diff/ and compare Go against PHP
#   make diff-test-ci     # require a PHP column in the committed fixture
#
# `make test` runs `diff-test-php`, so the PHP comparison is part of the regular
# verification. The recording goes to .diff/php-column.json: the committed
# fixture keeps being the Go baseline, so a PHP re-recording never hides a Go
# regression. Cases the harness cannot compare yet (no mock mail server) are
# marked PHPExempt in internal/diffharness/cases.go.
#
# A machine without a usable PHP backend cannot run that step: `make test
# SKIP_PHP=1` skips it and says so, everything else fails the run.

GO       ?= go
PHP      ?= php
BINARY   ?= go-backend
PKG      := ./...
FIXTURE  := testdata/step33/fixtures.json
PHP_COLUMN := .diff/php-column.json
PHP_TESTS  := ./internal/diffharness

.PHONY: all build build-release test vet test-unit fmt clean \
	diff-record diff-record-php diff-test diff-test-php diff-test-ci

all: build

build:
	$(GO) build -trimpath -o $(BINARY) .

# Release binaries are static and portable: no cgo (see SPEC.md).
build-release:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BINARY) .

# The SPEC.md verification shape: build, vet, test everything and compare the
# Go answers with the PHP backend.
test: vet
	$(GO) test $(PKG)
	@if [ "$(SKIP_PHP)" = "1" ]; then \
		echo "warning: SKIP_PHP=1 - the PHP column of the differential harness was NOT compared"; \
	else \
		$(MAKE) diff-test-php; \
	fi

vet:
	$(GO) build $(PKG)
	$(GO) vet $(PKG)

test-unit:
	$(GO) test $(PKG)

# Step 33 differential harness: record the Go golden responses. `-no-php` is the
# explicit offline opt-in; the fixture then has no PHP column.
diff-record:
	$(GO) run ./cmd/diffrecord -root .. -out $(FIXTURE) -no-php

# Record both backends into the committed fixture. Uses PHP_URL when given, else
# starts `php -S` on a prepared install tree, and fails the run when PHP cannot
# be recorded.
diff-record-php:
	@set -e; \
	extra=""; \
	if [ -n "$(PHP_URL)" ]; then extra="-php $(PHP_URL)"; fi; \
	$(GO) run ./cmd/diffrecord -root .. -out $(FIXTURE) -require-php $$extra

# Replay the recording. A missing Go row is recorded, so the first run after a
# case was added bootstraps it.
diff-test:
	$(GO) test $(PHP_TESTS) -run TestStep33Fixtures -count=1 -v

# The PHP column: record both backends into .diff/ and compare the current Go
# answers with them. The committed fixture is left untouched.
#
# Everything is done in the shell, so the target works with both GNU and BSD
# make; PHP_URL points at an already running PHP backend.
diff-test-php:
	@set -e; \
	if command -v $(PHP) >/dev/null 2>&1 || [ -n "$(PHP_URL)" ]; then \
		mkdir -p .diff; \
		extra=""; \
		if [ -n "$(PHP_URL)" ]; then extra="-php $(PHP_URL)"; fi; \
		$(GO) run ./cmd/diffrecord -root .. -out $(PHP_COLUMN) -require-php $$extra; \
		SNAPPYMAIL_DIFF_STRICT=1 SNAPPYMAIL_DIFF_FIXTURE=$(PHP_COLUMN) \
			$(GO) test $(PHP_TESTS) -run TestStep33Fixtures -count=1 -v; \
	else \
		echo "diff-test-php: no PHP backend (install php, set PHP_URL=…, or run 'make test SKIP_PHP=1')" >&2; \
		exit 1; \
	fi

# CI: re-record with the PHP backend and then verify that every case has both
# columns (a deleted PHP block fails the run).
diff-test-ci: diff-record-php
	SNAPPYMAIL_DIFF_STRICT=1 $(GO) test $(PHP_TESTS) -run TestStep33Fixtures -count=1 -v

fmt:
	$(GO) fmt $(PKG)

clean:
	$(GO) clean
	rm -rf $(BINARY) .diff
