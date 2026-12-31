ROOT_DIRECTORY := $(shell dirname $(realpath $(firstword $(MAKEFILE_LIST))))/../..

include $(ROOT_DIRECTORY)/go/paths.mk
include $(WORKSPACES_DIR)/common.mk
include $(TOOLS_MAKEFILE)

DIST_DIR=$(CLOUD_QUERY_DIR)/bin
BINARY_NAME=cloud-query

##@ Build and run

.PHONY: build ## build the cloud-query binary
build:
	@echo "Building cloud-query binary..."
	@CGO_ENABLED=0 go build -o "${DIST_DIR}/${BINARY_NAME}" cmd/*.go

.PHONY: image
image: ## build the Docker image
	@echo "Building cloud-query docker image..."
	docker build --no-cache -t cloud-query:latest -f Dockerfile ..
	@echo "Building cloud-query-db docker image..."
	docker build --no-cache -t cloud-query-db:latest -f db.Dockerfile .

.PHONY: run
run: down ## run the Docker compose
	@echo "Running cloud-query..."
	docker-compose up --build -d

.PHONY: down
down: ## stop the Docker compose
	@echo "Stopping cloud-query..."
	docker-compose down

.PHONY: clean
clean: ## clean up build/db artifacts
	@echo "Cleaning up"
	@rm -rf $(DIST_DIR)/dump/*

##@ Codegen

.PHONY: proto
proto: TOOL = protoc-gen-go protoc-gen-go-grpc
proto: --tool install-protoc ## generate gRPC client and server code
	$(PROTOC) \
        --plugin=protoc-gen-go=$(BINARIES_DIR)/protoc-gen-go \
        --plugin=protoc-gen-go-grpc=$(BINARIES_DIR)/protoc-gen-go-grpc \
		--go_out=. \
		--go_opt=module=github.com/pluralsh/plural/go/cloud-query \
		--go-grpc_out=. \
		--go-grpc_opt=module=github.com/pluralsh/plural/go/cloud-query \
        --proto_path=api/proto \
        api/proto/*.proto

##@ Test and lint

.PHONY: test
test: ## run tests
	@echo "Running tests..."
	go test ./...

##@ Docker Compose

.PHONY: up-docker
up-docker: ## build and run via docker compose
	docker compose -f docker-compose.yml up --build

.PHONY: test-docker
test-docker: ## run tests via docker compose
	@docker compose -f docker-compose.test.yml up --build --abort-on-container-exit --exit-code-from cloud-query-test; \
	status=$$?; \
	docker compose -f docker-compose.test.yml down; \
	exit $$status

.PHONY: build-docker
build-docker: ## build docker image via compose
	docker compose -f docker-compose.yml build

##@ Misc

.PHONY: --download-extensions
--download-extensions: ## INTERNAL: download postgres extensions
	@./hack/postgres.sh -p aws -d $(DIST_DIR) -v 1.30.2
	@./hack/postgres.sh -p gcp -d $(DIST_DIR) -v 1.13.0
	@./hack/postgres.sh -p azure -d $(DIST_DIR) -v 1.12.0
	@./hack/postgres.sh -p vsphere -d $(DIST_DIR) -v 0.1.0
