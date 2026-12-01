.DEFAULT_GOAL := help

OUT ?= infra
ADDR ?= localhost:8080

.PHONY: help run web dev build test test-short vet fmt clean

help: ## Show this help
	@awk 'BEGIN {FS = ":.*## "} /^[a-z-]+:.*## / {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)
	@echo
	@echo "  Variables: OUT=$(OUT) (output dir for 'run', must be empty or missing; not used by 'run web'), ADDR=$(ADDR) (for 'run web')"

run: ## Ask the questions and write the plan to OUT ('make run web': in the browser, as a zip download)
	go run ./cmd/cplan -out $(OUT) $(if $(filter web,$(MAKECMDGOALS)),-web -addr $(ADDR))

web: # only a flag for 'make run web'
	@:

dev: ## Run the web UI with live reload on http://localhost:8090: any .go or .html change rebuilds and refreshes the tab
	@echo "live reload: open http://localhost:8090 (not :8080)"
	go run github.com/air-verse/air@v1.67.4 -tmp_dir bin/air -build.cmd "go build -o bin/air/cplan ./cmd/cplan" \
		-build.entrypoint bin/air/cplan -build.args_bin "-web,-addr,localhost:8080" \
		-build.include_ext go,html -build.exclude_dir bin,infra -build.send_interrupt true \
		-proxy.enabled true -proxy.app_port 8080 -proxy.proxy_port 8090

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
