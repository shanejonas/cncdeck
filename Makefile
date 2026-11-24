.PHONY: build test vet demo

build:
	CGO_ENABLED=0 go build -o bin/cncdeck ./cmd/cncdeck

test:
	go test -race ./...

vet:
	go vet ./...

demo:
	go run ./cmd/cncdeck demo
