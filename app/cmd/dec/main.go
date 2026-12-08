package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"os"

	"hongguo-pc/internal/cenc"
)

func main() {
	f := flag.String("f", "raw.mp4", "in")
	k := flag.String("k", "", "key hex")
	o := flag.String("o", "out.mp4", "out")
	flag.Parse()
	b, err := os.ReadFile(*f)
	if err != nil {
		panic(err)
	}
	kb, _ := hex.DecodeString(*k)
	if err := cenc.Decrypt(b, kb); err != nil {
		panic(err)
	}
	os.WriteFile(*o, b, 0644)
	fmt.Println("ok", len(b))
}
