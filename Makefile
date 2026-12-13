.DEFAULT_GOAL := help
.PHONY: help build install test vet cross dist pins check cover clean

BINDIR ?= $(HOME)/.local/bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PLATFORMS := darwin/arm64 darwin/amd64 linux/arm64 linux/amd64 linux/arm windows/amd64
SHA256 = $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo shasum -a 256)

help:
	@printf '%s\n' \
		'Build' \
		'  build    build bin/zgap' \
		'  install  install zgap into BINDIR (default ~/.local/bin)' \
		'  dist     build zgap for each of PLATFORMS into dist/, with checksums.txt' \
		'' \
		'Checks' \
		'  test     run tests with the race detector' \
		'  vet      run go vet' \
		'  cross    compile every package for each of PLATFORMS, without cgo' \
		'  pins     go.mod and everything.hcl name the same Go' \
		'  check    run pins, gofmt, the cgo check, vet, test and cross' \
		'' \
		'Other' \
		'  cover    write coverage to cover.out and print a summary' \
		'  clean    remove bin/, dist/ and cover.out'

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/zgap .

install: build
	install -d "$(BINDIR)"
	install -m 0755 bin/zgap "$(BINDIR)/zgap"

test:
	go test -race ./...

vet:
	go vet ./...

cross:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; echo "build $$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 go build ./... || exit 1; \
	done

dist:
	@rm -rf dist && mkdir -p dist
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "dist/zgap-$$os-$$arch$$ext"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o dist/zgap-$$os-$$arch$$ext . || exit 1; \
	done
	cd dist && $(SHA256) zgap-* > checksums.txt

# go.mod's toolchain line sets the Go that CI and a release build with;
# everything.hcl pins the one everything's actions fetch. A Go bump moves
# both.
pins:
	@want=$$(sed -n 's/^toolchain go//p' go.mod); \
	for f in everything.hcl everything.hcl.lock; do \
		grep -q "version *= *\"$$want\"" $$f || { echo "$$f doesn't pin Go $$want, go.mod's toolchain: set it there, then everything lock -upgrade"; exit 1; }; \
	done

check: pins
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo 'gofmt needed'; exit 1; }
	@cgo="$$(CGO_ENABLED=1 go list -deps -f '{{if and .CgoFiles (not .Standard)}}{{.ImportPath}}{{end}}' ./...)"; test -z "$$cgo" || { echo "cgo in: $$cgo"; exit 1; }
	go vet ./...
	go test -race ./...
	@$(MAKE) --no-print-directory cross

cover:
	go test -coverprofile=cover.out ./...
	go tool cover -func=cover.out | tail -1

clean:
	rm -rf bin dist cover.out
