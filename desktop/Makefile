APP := fosmfrenzy
SERIAL_PORT ?= auto
SOAK ?= 3h30m

.PHONY: all build fosmctl fosmnotify notify notify-test run test test-hw soak analyze fmt tidy clean

all: build fosmctl fosmnotify

build:
	go mod tidy
	go build -o bin/$(APP) .

fosmctl:
	go build -o bin/fosmctl ./cmd/fosmctl

fosmnotify:
	go build -o bin/fosmnotify ./cmd/fosmnotify

# Telegram notifier (separate from the game; reads its log). See ../TESTPLAN.md.
notify: fosmnotify
	./bin/fosmnotify

notify-test: fosmnotify
	./bin/fosmnotify -test

run: build
	./bin/$(APP)

test:
	go vet ./...
	go test -race ./...

# Plays a 5 s game on the real controller (no presses needed).
test-hw:
	FOSM_SERIAL_PORT=$(SERIAL_PORT) go test ./internal/link/ -run Hardware -v -count=1

# Unattended reliability run: back-to-back games for $(SOAK), then a report.
soak: build fosmctl
	./bin/$(APP) -soak $(SOAK) -seconds 30
	./bin/fosmctl analyze

analyze: fosmctl
	./bin/fosmctl analyze

fmt:
	gofmt -w .

tidy:
	go mod tidy

clean:
	rm -rf bin/
