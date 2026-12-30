// The cloud worker handles one bounded request from stdin. No HTTP listener,
// Telegram credentials, client database or filesystem paths are needed.
package main

import (
	"os"
	"vpsbot/internal/telegram"
)

func main() {
	if telegram.Worker(os.Stdin, os.Stdout) != nil {
		os.Exit(1)
	}
}
