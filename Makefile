# Copyright (C) 2026 the uploady authors.
#
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this file,
# You can obtain one at https://mozilla.org/MPL/2.0/.

# uploady build and test targets.
#
# Requirements: Go 1.26 or newer. On macOS a C compiler (Xcode command line
# tools) is needed as well: the native FSEvents watcher uses cgo. Without
# cgo the macOS build still works but falls back to periodic scans.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/November-Zulu/uploady/internal/engine.Version=$(VERSION)
BIN     := bin/uploady

.PHONY: app app-test brand dmg licenses snapshots build build-all test test-short test-race vet fmt check install clean

# The default build links the local and SMB storage backends only.
build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/uploady

# Every storage backend rclone has (about 69 MB instead of 18 MB).
build-all:
	go build -tags allbackends -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/uploady

# The complete suite, including the large-file, high-volume and random-kill
# soak tests. Takes a few minutes.
test:
	go test -count=1 ./...

# Everything but the slow soak tests.
test-short:
	go test -count=1 -short ./...

test-race:
	go test -count=1 -short -race ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

# What a change has to pass.
check: vet test-race test

# The licence and notice files of every module linked into the program,
# for shipping with a binary.
licenses:
	scripts/licenses.sh bin/licenses

# --- The Mac app (macapp/) ---------------------------------------------------

# Uploady.app, with the service inside, in macapp/build.
app:
	macapp/build.sh

# A disk image to install the app from.
dmg: app
	macapp/make-dmg.sh

# The tests of the app: against a live service, and the installer against
# launchd under a test label. UPLOADY_SMB_TEST_ENV adds the SMB workflow.
app-test: build
	cd macapp && swift test

# Regenerate the brand assets (app icon, menu bar icons, lockups) from the
# drawing code.
brand:
	cd macapp && swift run UploadyBrand

# Render every screen of the app with sample data into macapp/build/snapshots.
snapshots:
	cd macapp && swift run UploadySnapshots build/snapshots

install: build
	./scripts/install.sh --binary $(BIN)

clean:
	rm -rf bin
