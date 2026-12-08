package main

import (
	"os"

	"github.com/ondrejsikax/metrics-generator/cmd"
)

func main() {
	os.Exit(cmd.Main(os.Args[1:]))
}
