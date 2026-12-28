.PHONY: build test diff-test asan-test bench clean fmt-check check-all

VELA := ./vela

build:
	go build -o $(VELA) ./cmd/vela

test: build
	go test -race ./...
	$(VELA) test std/ examples/

check-all: build
	$(VELA) check std/*.vela examples/*.vela

fmt-check: build
	$(VELA) fmt --check std/*.vela examples/*.vela

diff-test: build
	go test -v ./tests/differential/...

asan-test: build
	go test -v -tags velaasan ./tests/differential/... -run TestNativeSanitizerClean

bench: build
	go run ./tests/bench/run_bench.go

install: build
	install -d "$(HOME)/.local/bin"
	install -m 755 $(VELA) "$(HOME)/.local/bin/vela"
	@vsix=$$(python3 editors/vscode/package_vsix.py); \
	if command -v code >/dev/null 2>&1; then \
		code --install-extension "$$vsix" --force; \
	else \
		echo "VS Code CLI not found; packaged $$vsix"; \
	fi

clean:
	rm -f $(VELA) /tmp/vela_native_* /tmp/vela_c_*
