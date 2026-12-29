.PHONY: build release package test vet clean

NAME = silo-plugin-anime-season-manager
VERSION ?= $(shell sed -n 's/^  "version": "\(.*\)",/\1/p' manifest.json)
LDFLAGS = -s -w -X main.version=$(VERSION)
PLATFORMS = linux/amd64 linux/arm64

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o plugin .

# Static binaries for every platform in manifest.json, plus checksums.
release:
	mkdir -p dist
	for p in $(PLATFORMS); do \
	  GOOS=$${p%/*} GOARCH=$${p#*/} CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/plugin-$${p%/*}-$${p#*/} . || exit 1; \
	done
	cd dist && sha256sum plugin-linux-amd64 plugin-linux-arm64 > checksums.txt

# Zip for "Install from file" (linux/amd64): the binary and its manifest.
package: release
	rm -rf dist/pkg && mkdir -p dist/pkg
	cp dist/plugin-linux-amd64 dist/pkg/plugin
	./dist/pkg/plugin manifest > dist/pkg/manifest.json
	cd dist/pkg && rm -f ../$(NAME)-linux-amd64.zip && python3 -m zipfile -c ../$(NAME)-linux-amd64.zip plugin manifest.json

test:
	go test -race ./...

vet:
	go vet ./...

clean:
	rm -rf plugin dist
