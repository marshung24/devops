#!/bin/sh
# monitor-agent 手動換證：在受管主機以 root 產生、套用、查看收集器 API 的自簽憑證。
# 子指令、路徑與換證流程見 ../README.md〈換證〉；只依賴 openssl（OpenSSL 或 LibreSSL）。
set -eu

usage() {
	cat >&2 <<'EOF'
usage: agent-cert.sh issue --san <SAN> [--days N] [--config-dir DIR]
       agent-cert.sh apply [--connect HOST:PORT] [--wait SECONDS] [--config-dir DIR]
       agent-cert.sh show [--config-dir DIR]
EOF
	exit 2
}
die() { echo "agent-cert: $*" >&2; exit 1; }

# 平台差異：設定目錄預設、收集器帳號、重啟方式
case "$(uname -s)" in
Linux) dir=/etc/monitor-agent; acct=monitor-agent ;;
Darwin) dir=/usr/local/etc/monitor-agent; acct=_monitoragent ;;
*) die "unsupported platform: $(uname -s)" ;;
esac
restart() {
	if [ "$(uname -s)" = Darwin ]; then launchctl kickstart -k system/monitor-agent; else systemctl restart monitor-agent; fi
}

# 參數解析：子指令在前，選項在後
[ $# -ge 1 ] || usage
cmd=$1; shift
san= days=825 connect=127.0.0.1:9851 wait=30
while [ $# -gt 0 ]; do
	[ $# -ge 2 ] || usage
	case "$1" in
	--san) san=$2 ;;
	--days) days=$2 ;;
	--connect) connect=$2 ;;
	--wait) wait=$2 ;;
	--config-dir) dir=$2 ;;
	*) usage ;;
	esac
	shift 2
done
[ "$(id -u)" -eq 0 ] || die "must run as root"
crt=$dir/tls/agent.crt key=$dir/secrets/agent.key pend=$dir/pending

# fp 印憑證檔的 SHA-256 指紋（冒號分隔大寫 hex），即中央 --fingerprint 要登記的值
fp() { openssl x509 -in "$1" -noout -fingerprint -sha256 | cut -d= -f2; }
# served_fp 以 TLS 連本機 API，印線上憑證的指紋；連不上或 3 秒內握手未完成印空字串
served_fp() {
	out=$(mktemp)
	openssl s_client -connect "$connect" </dev/null >"$out" 2>/dev/null &
	pid=$!
	(sleep 3 && kill "$pid" 2>/dev/null) &
	killer=$!
	wait "$pid" 2>/dev/null || true
	kill "$killer" 2>/dev/null || true
	openssl x509 -in "$out" -noout -fingerprint -sha256 2>/dev/null | cut -d= -f2
	rm -f "$out"
}
# describe 印一張憑證的指紋、到期時間與 SAN
describe() {
	echo "$1"
	echo "  fingerprint: $(fp "$1")"
	echo "  $(openssl x509 -in "$1" -noout -enddate)"
	echo "  SAN: $(openssl x509 -in "$1" -noout -text | sed -n '/Subject Alternative Name/{n;s/^ *//;p;}')"
}

# issue：新私鑰與自簽憑證放 pending/，不動使用中的檔案
issue() {
	[ -n "$san" ] || die "--san is required, e.g. IP:192.0.2.10 or DNS:agent.lan.example.com"
	[ ! -e "$pend/agent.crt" ] && [ ! -e "$pend/agent.key" ] || die "$pend already has files; run apply or remove them first"
	umask 077
	mkdir -p "$pend"
	cnf=$pend/req.cnf
	# 設定檔寫法讓 OpenSSL 與 LibreSSL 都能帶 SAN（LibreSSL 舊版沒有 -addext）
	printf '[req]\ndistinguished_name=dn\nprompt=no\nx509_extensions=v3\n[dn]\nCN=monitor-agent\n[v3]\nsubjectAltName=%s\n' "$san" >"$cnf"
	openssl ecparam -name prime256v1 -genkey -noout -out "$pend/agent.key"
	if ! openssl req -new -x509 -key "$pend/agent.key" -days "$days" -config "$cnf" -out "$pend/agent.crt" 2>"$pend/err"; then
		cat "$pend/err" >&2
		rm -rf "$pend"
		die "openssl failed; check --san and --days"
	fi
	rm -f "$cnf" "$pend/err"
	describe "$pend/agent.crt"
	echo "next: register the fingerprint above with the central side, then run: agent-cert.sh apply"
}

# put 把 pending/ 的檔案放到使用位置並設權限：憑證 root 擁有 0644，私鑰收集器帳號擁有 0600
# 任一步失敗回非 0；呼叫端在條件式中使用，set -e 不作用，故逐步檢查
put() {
	cp "$1" "$crt.new" && chown root "$crt.new" && chmod 0644 "$crt.new" && mv "$crt.new" "$crt" || return 1
	cp "$2" "$key.new" && chown "$acct" "$key.new" && chmod 0600 "$key.new" && mv "$key.new" "$key" || return 1
}

# apply：備份 → 換檔 → 重啟 → 線上指紋等於新指紋才算成功；否則還原舊檔並重啟
apply() {
	[ -f "$pend/agent.crt" ] && [ -f "$pend/agent.key" ] || die "nothing to apply in $pend; run issue first"
	new=$(fp "$pend/agent.crt")
	if [ ! -e "$crt" ]; then
		put "$pend/agent.crt" "$pend/agent.key"
		rm -rf "$pend"
		echo "installed (first install, service not restarted): $new"
		return
	fi
	cp -p "$crt" "$crt.prev"
	cp -p "$key" "$key.prev"
	# 換檔、重啟任一失敗或期限內線上指紋不符，都走下方還原
	if put "$pend/agent.crt" "$pend/agent.key" && restart; then
		deadline=$(($(date +%s) + wait))
		while [ "$(date +%s)" -lt "$deadline" ]; do
			if [ "$(served_fp)" = "$new" ]; then
				rm -rf "$pend"
				echo "applied: $new"
				echo "previous files kept as $crt.prev and $key.prev"
				return
			fi
			sleep 1
		done
	fi
	# 新憑證沒生效：還原舊檔並重啟；pending/ 保留供排查
	rm -f "$crt.new" "$key.new"
	cp -p "$crt.prev" "$crt"
	cp -p "$key.prev" "$key"
	restart || die "new certificate not applied; restored previous files but restart failed (check the service manager)"
	die "new certificate not in service (replace, restart or fingerprint check within ${wait}s failed); restored previous files and restarted (check the service log)"
}

show() {
	found=
	for f in "$crt" "$pend/agent.crt"; do
		if [ -f "$f" ]; then describe "$f"; found=1; fi
	done
	[ -n "$found" ] || die "no certificate under $dir"
}

case "$cmd" in
issue) issue ;;
apply) apply ;;
show) show ;;
*) usage ;;
esac
