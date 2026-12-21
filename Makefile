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

# Checks only what ships in the binary: the build graph of the main package.
licenses:
	go run github.com/google/go-licenses@v1.6.0 check ./cmd/wisping \
		--ignore github.com/neverprepared/wisping \
		--allowed_licenses=$(ALLOWED_LICENSES)
