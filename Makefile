.PHONY: dev-image test build check image web release
DEV_IMAGE ?= zabbix-proxy-dev
IMAGE ?= zabbix-proxy:dev
OUT ?= bin
DOCKER_RUN = docker run --rm -v "$(CURDIR):/src" -v "$(HOME)/go/pkg/mod:/go/pkg/mod" -v zabbix-proxy-go-build:/root/.cache/go-build $(DEV_IMAGE)
dev-image:
	docker build -f Dockerfile.dev -t $(DEV_IMAGE) .
test:
	$(DOCKER_RUN) go test -race ./...
build:
	$(DOCKER_RUN) go build -trimpath -o $(OUT)/zabbix-proxy ./cmd/zabbix-proxy
	$(DOCKER_RUN) go build -trimpath -o $(OUT)/mock-dataway ./cmd/mock-dataway
check:
	$(DOCKER_RUN) go vet ./...

release:
	sh scripts/package-linux-release.sh "$(VERSION)"

image:
	$(MAKE) OUT=bin build
	docker build -t $(IMAGE) .

web:
	npm ci --prefix web --legacy-peer-deps --no-audit --no-fund
	npm run --prefix web build
