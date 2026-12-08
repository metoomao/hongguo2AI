package main

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"strconv"
)

func main() {
	in, _ := os.Open(os.Args[1])
	src, _ := png.Decode(in)
	x0, _ := strconv.Atoi(os.Args[2])
	y0, _ := strconv.Atoi(os.Args[3])
	x1, _ := strconv.Atoi(os.Args[4])
	y1, _ := strconv.Atoi(os.Args[5])
	scale, _ := strconv.Atoi(os.Args[6])
	w, h := (x1-x0)*scale, (y1-y0)*scale
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(x, y, src.At(x0+x/scale, y0+y/scale))
		}
	}
	out, _ := os.Create(os.Args[7])
	png.Encode(out, dst)
	out.Close()
	fmt.Println("ok", w, h)
}
