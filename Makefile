BIN := redmine-mcp

# ソケットに接続できるユーザー（エージェントを動かすユーザー）。system unit で使う
CLIENT_USER ?= $(or $(SUDO_USER),$(USER))

# system unit
SYS_BIN_DIR  := /opt/redmine-mcp
SYS_CRED_DIR := /etc/credstore.encrypted
SYS_UNIT_DIR := /etc/systemd/system

# user unit
CONFIG_HOME   := $(or $(XDG_CONFIG_HOME),$(HOME)/.config)
USER_BIN_DIR  := $(HOME)/.local/bin
USER_CRED_DIR := $(CONFIG_HOME)/credstore.encrypted
USER_UNIT_DIR := $(CONFIG_HOME)/systemd/user

.PHONY: all build vet check-env clean
.PHONY: install-system uninstall-system logs-system
.PHONY: install-user uninstall-user logs-user

all: build

build:
	go build -o $(BIN) .

vet:
	go vet ./...

check-env:
	@test -n "$$REDMINE_BASEURL" || { echo "REDMINE_BASEURL is not set" >&2; exit 1; }
	@test -n "$$REDMINE_APIKEY" || { echo "REDMINE_APIKEY is not set" >&2; exit 1; }

# system unit（DynamicUser）としてインストールする。環境変数 REDMINE_BASEURL と REDMINE_APIKEY が必要（sudo を使う）
install-system: check-env build
	@test -n "$(CLIENT_USER)" -a "$(CLIENT_USER)" != root || { echo "CLIENT_USER must be a non-root user" >&2; exit 1; }
	# 実行ファイルは root 所有にしてエージェントから書き換えられないようにする
	sudo install -d -o root -g root -m 0755 $(SYS_BIN_DIR)
	sudo install -o root -g root -m 0755 $(BIN) $(SYS_BIN_DIR)/$(BIN)
	# API キーを暗号化 Credential にする（平文ファイルは作らない）
	sudo install -d -o root -g root -m 0700 $(SYS_CRED_DIR)
	printf %s "$$REDMINE_APIKEY" \
	| sudo systemd-creds encrypt --name=redmine-apikey - $(SYS_CRED_DIR)/redmine-apikey
	sed "s|@CLIENT_USER@|$(CLIENT_USER)|" systemd/system/redmine-mcp.socket \
	| sudo install -o root -g root -m 0644 /dev/stdin $(SYS_UNIT_DIR)/redmine-mcp.socket
	sed "s|@REDMINE_BASEURL@|$$REDMINE_BASEURL|" systemd/system/redmine-mcp@.service \
	| sudo install -o root -g root -m 0644 /dev/stdin $(SYS_UNIT_DIR)/redmine-mcp@.service
	sudo systemctl daemon-reload
	sudo systemctl enable redmine-mcp.socket
	sudo systemctl restart redmine-mcp.socket

uninstall-system:
	-sudo systemctl disable --now redmine-mcp.socket
	-sudo systemctl stop 'redmine-mcp@*.service'
	sudo rm -f $(SYS_UNIT_DIR)/redmine-mcp.socket $(SYS_UNIT_DIR)/redmine-mcp@.service
	sudo systemctl daemon-reload
	sudo rm -f $(SYS_BIN_DIR)/$(BIN)
	-sudo rmdir $(SYS_BIN_DIR)
	sudo rm -f $(SYS_CRED_DIR)/redmine-apikey

logs-system:
	sudo journalctl -u 'redmine-mcp@*' -e

# user unit としてインストールする。環境変数 REDMINE_BASEURL と REDMINE_APIKEY が必要（sudo 不要）
install-user: check-env build
	@test "$$(id -u)" != 0 || { echo "install-user must not be run as root" >&2; exit 1; }
	install -d $(USER_BIN_DIR)
	install -m 0755 $(BIN) $(USER_BIN_DIR)/$(BIN)
	# API キーをユーザースコープの暗号化 Credential にする（平文ファイルは作らない）
	install -d -m 0700 $(USER_CRED_DIR)
	printf %s "$$REDMINE_APIKEY" \
	| systemd-creds --user encrypt --name=redmine-apikey - $(USER_CRED_DIR)/redmine-apikey
	install -d $(USER_UNIT_DIR)
	install -m 0644 systemd/user/redmine-mcp.socket $(USER_UNIT_DIR)/redmine-mcp.socket
	sed "s|@REDMINE_BASEURL@|$$REDMINE_BASEURL|" systemd/user/redmine-mcp@.service > $(USER_UNIT_DIR)/redmine-mcp@.service
	systemctl --user daemon-reload
	systemctl --user enable redmine-mcp.socket
	systemctl --user restart redmine-mcp.socket

uninstall-user:
	-systemctl --user disable --now redmine-mcp.socket
	-systemctl --user stop 'redmine-mcp@*.service'
	rm -f $(USER_UNIT_DIR)/redmine-mcp.socket $(USER_UNIT_DIR)/redmine-mcp@.service
	systemctl --user daemon-reload
	rm -f $(USER_BIN_DIR)/$(BIN) $(USER_CRED_DIR)/redmine-apikey

logs-user:
	journalctl --user -u 'redmine-mcp@*' -e

clean:
	rm -f $(BIN)
