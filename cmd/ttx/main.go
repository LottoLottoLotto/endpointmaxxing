package main

import (
	"os"

	"github.com/LottoLottoLotto/endpointmaxxing/internal/cli"
)

func main() {
	os.Exit(cli.MainTTX(os.Args[1:]))
}
