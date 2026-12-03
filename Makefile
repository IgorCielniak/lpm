GO      ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/IgorCielniak/getod/internal/cli.Version=$(VERSION)
export CGO_ENABLED = 0

TARGETS := linux/amd64 linux/arm64 linux/arm/7 linux/386 linux/riscv64 android/arm64

.PHONY: build test live vet cross clean install

build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/getod ./cmd/getod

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
		out=dist/getod-$$os-$$arch; [ "$$arch" = arm ] && out=$$out"v$$arm"; \
		echo "  $$out"; \
		GOOS=$$os GOARCH=$$arch GOARM=$$( [ "$$arch" = arm ] && echo $$arm ) \
			$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $$out ./cmd/getod || exit 1; \
		cp $$out dist/lpm-$${out#dist/getod-}; \
	done
	@# the lpm-* copies let installs from before the rename (v0.2.0) self-update

install: build
	install -Dm755 bin/getod $(DESTDIR)$${PREFIX:-$$HOME/.local}/bin/getod

clean:
	rm -rf bin dist
