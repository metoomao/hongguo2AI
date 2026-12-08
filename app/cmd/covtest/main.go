package main

import (
	"fmt"
	"image/jpeg"
	"net/http"
	"os"
	"time"

	"github.com/gen2brain/h265/heic"
)

func main() {
	url := os.Args[1]
	resp, err := http.Get(url)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()
	t0 := time.Now()
	img, err := heic.Decode(resp.Body)
	if err != nil {
		panic(err)
	}
	fmt.Println("decode:", time.Since(t0), "type:", fmt.Sprintf("%T", img), "bounds:", img.Bounds())
	f, _ := os.Create("cover.jpg")
	jpeg.Encode(f, img, &jpeg.Options{Quality: 82})
	f.Close()
	st, _ := os.Stat("cover.jpg")
	fmt.Println("jpeg size:", st.Size())
}
