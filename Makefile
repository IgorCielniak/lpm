GO      ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/IgorCielniak/lpm/internal/cli.Version=$(VERSION)
export CGO_ENABLED = 0

TARGETS := linux/amd64 linux/arm64 linux/arm/7 linux/386 linux/riscv64 android/arm64

.PHONY: build test live vet cross release clean install

build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/lpm ./cmd/lpm

test:
	$(GO) test ./...

live:
	$(GO) test -tags live -v ./internal/livetest/

vet:
	$(GO) vet ./...
	@test -z "$$(gofmt -l cmd internal)" || (gofmt -l cmd internal; exit 1)

cross:
	@mkdir -p dist
	@for t in $(TARGETS); do \
		os=$${t%%/*}; rest=$${t#*/}; arch=$${rest%%/*}; arm=$${rest#*/}; \
		out=dist/lpm-$$os-$$arch; [ "$$arch" = arm ] && out=$$out"v$$arm"; \
		echo "  $$out"; \
		GOOS=$$os GOARCH=$$arch GOARM=$$( [ "$$arch" = arm ] && echo $$arm ) \
			$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $$out ./cmd/lpm || exit 1; \
		cp $$out dist/getod-$${out#dist/lpm-}; \
	done
	@# the getod-* copies let v0.3.x installs (when lpm was named getod) self-update

# release: binaries, SHA256SUMS and its Ed25519 signature (SHA256SUMS.sig),
# which lpm self-update and install.sh check against the key built into lpm.
SIGNING_KEY ?= $(HOME)/.config/lpm-release/release-key.pem

release: cross
	cd dist && sha256sum lpm-* getod-* > SHA256SUMS
	openssl pkeyutl -sign -inkey '$(SIGNING_KEY)' -rawin -in dist/SHA256SUMS -out dist/SHA256SUMS.sig
	@cp install.sh dist/install.sh
	@echo "dist/ is ready: upload everything in it"

install: build
	install -Dm755 bin/lpm $(DESTDIR)$${PREFIX:-$$HOME/.local}/bin/lpm

clean:
	rm -rf bin dist
