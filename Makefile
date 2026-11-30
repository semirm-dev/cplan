.DEFAULT_GOAL := help

OUT ?= infra
ADDR ?= localhost:8080

.PHONY: help run web build test test-short vet fmt clean

help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "} /^[a-z-]+:.*## / {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@echo
	@echo "  Variables: OUT=$(OUT) (output dir for 'run', must be empty or missing; not used by 'run web'), ADDR=$(ADDR) (for 'run web')"

run: ## Ask the questions and write the plan to OUT ('make run web': in the browser, as a zip download)
	go run ./cmd/cplan -out $(OUT) $(if $(filter web,$(MAKECMDGOALS)),-web -addr $(ADDR))

web: # only a flag for 'make run web'
	@:

build: ## Build bin/cplan
	go build -o bin/cplan ./cmd/cplan

test: ## Run all tests, including terraform fmt + validate on generated output
	go test ./...

test-short: ## Run tests without terraform (no provider download)
	go test -short ./...

vet: ## Run gofmt check and go vet
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...

fmt: ## Format Go code
	gofmt -w .

clean: ## Remove the built binary
	rm -f bin/cplan
