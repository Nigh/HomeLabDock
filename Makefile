.PHONY: web test vet build e2e-compose clean

web:
	cd web && npm ci && npm run build

test:
	go test ./...
	sh tests/scripts/backup_restore.sh
	sh tests/scripts/pm2_snapshot.sh
	sh tests/scripts/systemd_user_snapshot.sh
	sh tests/scripts/systemd_system_snapshot.sh
	cd web && npm run test
	cd web && npm run check

vet:
	go vet ./...

build: web
	mkdir -p bin
	go build -trimpath -o bin/homelabdock-server ./cmd/server
	go build -trimpath -o bin/homelabdock-client ./cmd/client
	go build -trimpath -o bin/labctl ./cmd/labctl

e2e-compose:
	sh tests/scripts/e2e-compose.sh

clean:
	rm -rf bin internal/webui/dist/assets
