PROJECT=$(shell basename $(CURDIR))
VERSION ?= $(shell git describe --tags --abbrev=0 2>/dev/null || echo v0.0.0-dev)
LDFLAGS := -X paepcke.de/mindstore/internal/version.Version=$(VERSION)


all: info

info: 
	echo "$(PROJECT) $(VERSION)"

build:
	touch $(PROJECT) && rm $(PROJECT)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o ./${PROJECT} ./cmd/$(PROJECT)

update: 
	git pull
	git pull --tags 

push: update
	git push 
	git push --tags

run: build
	DEBUG=true \
	BIND_ADDR=0.0.0.0:7230 \
	OIDC_ISSUER=https://sso.example.com \
	OIDC_CLIENT_ID=mindstore \
	OIDC_CLIENT_SECRET=insecure_secret \
	OIDC_REDIRECT_URL=https://mindstore.example.com/api/auth/callback \
	OIDC_ADMIN_GROUP=admin-mindstore \
	OIDC_PROVIDER_NAME=Authelia \
	BRAND_NAME='Mindstore' \
	BRAND_COMPANY_NAME='Example GmbH' \
	BRAND_LOGO_URL='https://cdn.example.com/branding/logo.png' \
	BRAND_LOGO_DARK_URL='https://cdn.example.com/branding/logo-dark.svg' \
	BRAND_VENDOR_URL=https://example.com \
	MINDSTORE_LOGIN_LINE1='Willkommen im Mindstore.' \
	MINDSTORE_LOGIN_LINE2='Ein lebendiger Gedächtnisraum für das ganze Team.' \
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


.PHONY: all build update run deps icons fonts generate check test test-full test-race
