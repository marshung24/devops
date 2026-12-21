#!/bin/sh
# 輸出主機開機秒數（JSON 一行）；/proc 為主機視角，靠 agent2 的 pid: host
if read -r up _ < /proc/uptime 2>/dev/null; then
  printf '{"value": %s}\n' "${up%.*}"
else
  printf '{"error": "讀不到 /proc/uptime"}\n'
fi
