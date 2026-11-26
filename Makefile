.PHONY: test
test:
	go test -race ./...
	cd cmd/dockermanage && go test -race ./...

.PHONY: lint
lint:
	go vet ./...
	golangci-lint run ./...
	cd cmd/dockermanage && go vet ./... && golangci-lint run ./...

# The command is tidied against the library in this repository, because a lockstep release pins
# it to the library version that is released with it.
.PHONY: tidy
tidy:
	GOWORK=off go mod tidy
	cd cmd/dockermanage && go mod edit -replace=github.com/pressly/dockermanage=../.. && \
		{ GOWORK=off go mod tidy; status=$$?; go mod edit -dropreplace=github.com/pressly/dockermanage; exit $$status; }

# Usage: make release VERSION=v0.1.0
.PHONY: release
release:
	./scripts/release.sh $(VERSION)
