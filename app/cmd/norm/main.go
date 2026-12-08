package main

import (
	"fmt"
	"os"

	"hongguo-pc/internal/cenc"
)

func main() {
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	if err := cenc.Normalize(data); err != nil {
		panic(err)
	}
	if err := os.WriteFile(os.Args[2], data, 0o644); err != nil {
		panic(err)
	}
	fmt.Println("ok", len(data))
}
