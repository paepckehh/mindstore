PROJECT=$(shell basename $(CURDIR))
VERSION ?= $(shell git describe --tags --abbrev=0 2>/dev/null || echo v0.0.0-dev)
LDFLAGS := -X paepcke.de/mindstore/internal/version.Version=$(VERSION)


all: info

info: 
	echo "$(PROJECT) $(VERSION)"

build:
	touch $(PROJECT) && rm $(PROJECT)
	go build -ldflags "$(LDFLAGS)" -o ./${PROJECT} ./cmd/$(PROJECT)

update: 
	git pull
	git pull --tags 

push: update
	git push 
	git push --tags

deploy-prod-nix: update build 
	sudo -v
	sudo mkdir -p /nix/persist/root/bin || true
	sudo touch /nix/persist/root/bin/$(PROJECT) || true
	sudo touch /nix/persist/root/bin/$(PROJECT).old || true
	sudo cp -af /nix/persist/root/bin/$(PROJECT).old /nix/persist/root/bin/$(PROJECT).old2 || true 
	sudo cp -af /nix/persist/root/bin/$(PROJECT) /nix/persist/root/bin/$(PROJECT).old || true 
	sudo systemctl stop $(PROJECT).service || true
	sudo mv -f ./$(PROJECT) /nix/persist/root/bin/$(PROJECT) || true
	sudo systemctl start $(PROJECT).service

run: update build 
	DEBUG=true \
	BIND_ADDR=0.0.0.0:7230 \
	OIDC_ISSUER=https://sso.dbt.corp \
	OIDC_CLIENT_ID=mindstore \
	OIDC_CLIENT_SECRET=insecure_secret \
	OIDC_REDIRECT_URL=https://mindstore.dbt.corp/api/auth/callback \
	OIDC_ADMIN_GROUP=admin-mindstore \
	OIDC_PROVIDER_NAME=Authelia \
	BRAND_NAME='Debitor' \
	BRAND_COMPANY_NAME='Debitor Inkasso GmbH' \
	BRAND_LOGO_URL='https://res.dbt.corp/branding/debitor.png' \
	BRAND_LOGO_DARK_URL='https://res.dbt.corp/branding/debitor_dark.svg' \
	BRAND_VENDOR_URL=https://start.dbt.corp \
	MINDSTORE_LOGIN_LINE1='Der Mindstore Hive der Debitor-Inkasso GmbH.' \
	MINDSTORE_LOGIN_LINE2='⛅ Eine Debitor interne DebiCloud App. ⛅' \
	MINDSTORE_LOGIN_LINE3='👍 Hab einen guten Start in den Tag! 👍' \
	./$(PROJECT)

deps:
	rm -rf go.mod go.sum
	go mod init paepcke.de/$(PROJECT)
	go mod tidy -v
# Half the cores (rounded up, never 0: go rejects -p 0 on a one-core machine).
NPROC := $(shell nproc)
JOBS := $(shell echo $$(( ($(NPROC) + 1) / 2 )))

# Both test targets carry TWO bounds: Go's per-package timeout and an outer
# `timeout` kill switch, so no run outlives its cap.
check:
	gofmt -l .
	go vet ./...
	go mod tidy -diff

test:
	timeout 240 go test -count=1 -short -timeout 180s -parallel $(JOBS) -p $(JOBS) ./...

test-full:
	timeout 240 go test -count=1 -timeout 180s -parallel $(JOBS) -p $(JOBS) ./...

# -race needs cgo: enabled for the test run only.
test-race:
	timeout 1500 env CGO_ENABLED=1 GOGC=300 go test -count=1 -race -timeout 1440s -parallel $(JOBS) -p $(JOBS) ./...

cloc:
	go run github.com/boyter/scc/v4@latest


.PHONY: all build update deploy-test-nix run deps icons fonts generate check test test-full test-race
