VERSION ?= 1.0.0
.PHONY: build test race release docker
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/epimetheus ./cmd/epimetheus
test:
	go test ./...
race:
	go test -race -count=1 ./...
release:
	for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do \
	  GOOS=$${t%/*} GOARCH=$${t#*/} CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" \
	  -o dist/epimetheus-$${t%/*}-$${t#*/}$$( [ $${t%/*} = windows ] && echo .exe ) ./cmd/epimetheus ; done
docker:
	docker build -t epimetheus:$(VERSION) .
