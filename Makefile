# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors

ALLOWED_LICENSES := MIT,ISC,BSD-2-Clause,BSD-3-Clause,0BSD,Unlicense,CC0-1.0

.PHONY: build test lint licenses

build:
	go build -o bin/wisping ./cmd/wisping

test:
	go test -race ./...

lint:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)
	go vet ./...
	./scripts/check-headers.sh

# Checks the whole module (./...), not just ./cmd/wisping: the store, and with
# it the SQLite driver's module graph, is not yet imported by cmd, so a
# narrower scope would leave those dependencies unchecked.
#
# modernc.org/mathutil v1.7.1 is BSD-3-Clause, but go-licenses v1.6.0
# misclassifies its LICENSE as Unknown, so it is ignored here. The exception
# is per-module and per-version: re-read mathutil's LICENSE and re-check this
# ignore whenever mathutil's version changes. Plan 8's notice generation must
# not inherit this ignore; it must still include mathutil and its licence.
licenses:
	go run github.com/google/go-licenses@v1.6.0 check ./... \
		--ignore github.com/neverprepared/wisping \
		--ignore modernc.org/mathutil \
		--allowed_licenses=$(ALLOWED_LICENSES)
