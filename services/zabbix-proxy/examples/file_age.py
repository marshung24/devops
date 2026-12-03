"""輸出主機上某個檔案距今未更新的秒數（JSON 一行）；主機根目錄唯讀掛在 /hostfs。"""
import json
import os
import sys
import time

HOSTFS = "/hostfs"


def main() -> None:
    if len(sys.argv) != 2 or not sys.argv[1].startswith("/"):
        print(json.dumps({"error": "需要一個以 / 開頭的主機路徑"}, ensure_ascii=False))
        return
    path = os.path.join(HOSTFS, sys.argv[1].lstrip("/"))
    try:
        age = int(time.time() - os.stat(path).st_mtime)
    except OSError as exc:
        print(json.dumps({"error": f"{sys.argv[1]}: {exc.strerror}"}, ensure_ascii=False))
        return
    print(json.dumps({"value": age}))


main()
