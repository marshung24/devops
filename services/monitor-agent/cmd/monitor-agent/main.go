// monitor-agent：受管主機收集器常駐程序的進入點；子指令與組裝在 internal/daemon。
package main

import (
	"os"

	"monitor-agent/internal/daemon"
)

// 建置時由 -ldflags -X 寫入
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	os.Exit(daemon.Main(os.Args[1:], version, commit))
}
