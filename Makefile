VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: dev test test-fast windows icons release

dev: ## run the agent here: windowed Chrome, logs in the terminal, http://localhost:7878/setup
	HAMMOCK_NO_DISPLAY=1 go run . run --dev

test: ## everything, including the real-Chrome tests against the fake streaming site
	go vet ./... && GOOS=windows go vet . && go test ./...

test-fast: ## skip the Chrome tests
	HAMMOCK_SKIP_CHROME=1 go test ./...

windows: ## build dist/hammock.exe (no console window)
	GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H=windowsgui $(LDFLAGS)" -o dist/hammock.exe .

icons: ## redraw web/icons from services.json (needs Chrome)
	go run ./tools/genicons

release: ## make release V=0.2.0 — tags and pushes; GitHub Actions publishes hammock.exe
	@test -n "$(V)" || (echo "usage: make release V=0.2.0" && exit 1)
	git tag v$(V) && git push origin main v$(V)
