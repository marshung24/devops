#!/usr/bin/env bash
# 新增狀態頁的 Basic Auth 帳號並立即套用。在主機 ~/hes-proxy-watcher/ 執行：./add-user.sh <帳號>，密碼於執行時輸入。
# 只改主機的 .env；完成後須抄回本機 .env.<主機名>，否則下次 tools/install.sh 同步會蓋掉新帳號。
set -euo pipefail
cd "$(dirname "$0")"
[[ $# -eq 1 && "$1" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "用法：./add-user.sh <帳號>（限英數字與 . _ -）" >&2; exit 2; }
user=$1

# 前置檢查：.env 須為單引號包住的 htpasswd 清單，且帳號尚未存在
line=$(grep -E "^WATCHER_AUTH_USERS='.+'\$" .env) || { echo ".env 的 WATCHER_AUTH_USERS 須有值並以單引號包住，未修改" >&2; exit 1; }
[[ "${line//\'/,}" != *",$user:"* ]] || { echo "$user 已存在，未修改" >&2; exit 1; }

# 讀密碼：不回顯、不進指令列與 history
read -rsp "$user 的新密碼：" pw; echo
read -rsp "再輸入一次：" again; echo
[[ -n "$pw" && "$pw" == "$again" ]] || { echo "密碼空白或兩次不同，未修改" >&2; exit 1; }

# 產生 bcrypt 雜湊並附加到既有帳號之後；就地覆寫以保留 .env 的權限
hash=$(printf '%s\n' "$pw" | docker run --rm -i httpd:2.4-alpine htpasswd -niB "$user" | tr -d '\r\n')
[[ "$hash" == "$user:\$2y\$"* ]] || { echo "雜湊產生失敗，未修改" >&2; exit 1; }
new=$(ADD="$hash" awk '/^WATCHER_AUTH_USERS=/ {$0 = substr($0, 1, length($0) - 1) "," ENVIRON["ADD"] "\047"} 1' .env)
printf '%s\n' "$new" > .env
echo "已寫入 .env，套用中"

# 套用並以新帳號實際登入；帳密經 stdin 傳給 curl
docker compose up -d
sleep 8
url=$(sed -n 's/^DASHBOARD_URL=//p' .env | tr -d "\"'")
esc=${pw//\\/\\\\}
esc=${esc//\"/\\\"}
printf 'user = "%s:%s"\n' "$user" "$esc" \
  | curl -sk -m 10 -K - -o /dev/null -w "以 $user 登入：HTTP %{http_code}（200 為成功）\n" "$url/"
echo "⚠️ 請將 .env 的 WATCHER_AUTH_USERS 抄回本機 .env.<主機名>，否則下次同步會蓋掉 $user"
