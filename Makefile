.PHONY: build test vet fmt tidy clean

build: ## Build the askur-find binary
	go build -o askur-find ./cmd/askur-find

test: ## All tests with the race detector; no services needed
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

tidy: ## Fail when go.mod or go.sum would change
	go mod tidy -diff

clean:
	rm -f askur-find
