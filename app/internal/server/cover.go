package server

// 封面代理：红果给的是签名 HEIC（或大尺寸 JPEG），浏览器放不出来，这里转成
// JPEG 落盘缓存。三件事决定了首屏快不快：
//  1. 尺寸——原图常常 1200×1716、350KB，而卡片只显示 180px 宽。不缩的话
//     首屏四十张要传 6MB，解码时每张还占 8MB 内存；
//  2. 并发——四十张图同时来，解码和编码都是 CPU 活，得限流；
//  3. 去重——同一张图被卡片和详情页同时要时，只应该解一次。

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gen2brain/h265/heic"
)

// coverMaxWidth 是落盘封面的目标宽度。卡片海报约 180px，2x 屏 360，
// 取 400 留一点余量；再大就是纯浪费流量和内存。
const coverMaxWidth = 400

const coverUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124 Safari/537.36"

// coverCall 是一次正在进行的封面抓取，同 key 的并发请求共享它。
type coverCall struct {
	wg  sync.WaitGroup
	b   []byte
	err error
}

func (s *Server) initCover() {
	s.coverOnce.Do(func() {
		s.coverClient = &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 32,
				IdleConnTimeout:     90 * time.Second,
				DisableCompression:  true,
			},
		}
		// 同时最多解六张：HEIC 解码吃 CPU，一张 1200 宽的图占 8MB 内存，
		// 四十张一起上会把内存和 CPU 同时打满，反而更慢。
		s.coverSem = make(chan struct{}, 6)
		s.coverInf = map[string]*coverCall{}
	})
}

func (s *Server) handleCover(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("u")
	key := r.URL.Query().Get("k")
	if raw == "" {
		http.NotFound(w, r)
		return
	}
	if key == "" {
		key = "x"
	}
	key = strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return r
		}
		return -1
	}, key)
	s.initCover()

	cachePath := filepath.Join(s.Cover, key+".jpg")
	if st, err := os.Stat(cachePath); err == nil && st.Size() > 0 {
		s.shrinkCached(cachePath)
		// ServeFile 带 Last-Modified，浏览器再来时会走 304，不必重传整张图。
		// Cache-Control 得自己加：ServeFile 只管条件请求，不管强缓存。
		w.Header().Set("Cache-Control", "public, max-age=604800")
		http.ServeFile(w, r, cachePath)
		return
	}

	u, err := url.Parse(raw)
	if err != nil || !allowedCoverHost(u.Hostname()) {
		http.NotFound(w, r)
		return
	}

	b, err := s.coverLoad(key, raw)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=604800")
	w.Write(b)
}

// coverLoad 保证同一个 key 同时只有一次抓取，其余请求等结果。
func (s *Server) coverLoad(key, raw string) ([]byte, error) {
	s.coverMu.Lock()
	if c, ok := s.coverInf[key]; ok {
		s.coverMu.Unlock()
		c.wg.Wait()
		return c.b, c.err
	}
	c := &coverCall{}
	c.wg.Add(1)
	s.coverInf[key] = c
	s.coverMu.Unlock()

	defer func() {
		s.coverMu.Lock()
		delete(s.coverInf, key)
		s.coverMu.Unlock()
		c.wg.Done()
	}()

	c.b, c.err = s.fetchCover(key, raw)
	return c.b, c.err
}

func (s *Server) fetchCover(key, raw string) ([]byte, error) {
	s.coverSem <- struct{}{}
	defer func() { <-s.coverSem }()

	req, err := http.NewRequest("GET", raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", coverUA)
	resp, err := s.coverClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("封面状态 %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	img, err := decodeCover(data)
	if err != nil {
		return nil, err
	}
	return s.writeCover(filepath.Join(s.Cover, key+".jpg"), img)
}

// writeCover 缩放后原子落盘，返回编码好的 JPEG（调用方直接拿去回响应，
// 不用再读一次文件）。
func (s *Server) writeCover(p string, img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(48 << 10)
	if err := jpeg.Encode(&buf, scaleDown(img, coverMaxWidth), &jpeg.Options{Quality: 82}); err != nil {
		return nil, err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err == nil {
		os.Rename(tmp, p)
	}
	return buf.Bytes(), nil
}

// shrinkCached 把旧版本没缩过尺寸的缓存就地降一次，省得为了改尺寸重新走网络。
// 小文件（<100KB）基本都是已经缩过的，直接跳过，不让它拖慢每次命中。
func (s *Server) shrinkCached(p string) {
	st, err := os.Stat(p)
	if err != nil || st.Size() < 100<<10 {
		return
	}
	f, err := os.Open(p)
	if err != nil {
		return
	}
	cfg, _, cerr := image.DecodeConfig(f)
	f.Close()
	if cerr != nil || cfg.Width <= coverMaxWidth*5/4 {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return
	}
	s.writeCover(p, img)
}

// scaleDown 双线性缩到指定宽度（保持宽高比），只缩不放。
// 先横向缩到目标宽度，再纵向缩到目标高度：两步各是一次一维插值，
// 比二维同时采样少一半乘法，对封面这种量级已经够快。
func scaleDown(src image.Image, dstW int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if dstW <= 0 || sw <= dstW || sh <= 0 {
		d := image.NewRGBA(image.Rect(0, 0, sw, sh))
		draw.Draw(d, d.Bounds(), src, b.Min, draw.Src)
		return d
	}
	dstH := sh * dstW / sw
	if dstH < 1 {
		dstH = 1
	}

	x0, x1, xw := taps(sw, dstW)
	tmp := image.NewRGBA(image.Rect(0, 0, dstW, sh))
	for y := 0; y < sh; y++ {
		sy := b.Min.Y + y
		row := tmp.Pix[y*tmp.Stride:]
		for x := 0; x < dstW; x++ {
			cr0, cg0, cb0, ca0 := src.At(b.Min.X+x0[x], sy).RGBA()
			cr1, cg1, cb1, ca1 := src.At(b.Min.X+x1[x], sy).RGBA()
			w1 := uint32(xw[x])
			w0 := 256 - w1
			i := x * 4
			row[i] = uint8(((cr0>>8)*w0 + (cr1>>8)*w1) >> 8)
			row[i+1] = uint8(((cg0>>8)*w0 + (cg1>>8)*w1) >> 8)
			row[i+2] = uint8(((cb0>>8)*w0 + (cb1>>8)*w1) >> 8)
			row[i+3] = uint8(((ca0>>8)*w0 + (ca1>>8)*w1) >> 8)
		}
	}

	y0, y1, yw := taps(sh, dstH)
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		r0 := tmp.Pix[y0[y]*tmp.Stride:]
		r1 := tmp.Pix[y1[y]*tmp.Stride:]
		out := dst.Pix[y*dst.Stride:]
		w1 := uint32(yw[y])
		w0 := 256 - w1
		for i := 0; i < dstW*4; i++ {
			out[i] = uint8((uint32(r0[i])*w0 + uint32(r1[i])*w1) >> 8)
		}
	}
	return dst
}

// taps 预算每一列（行）落在源图哪两个相邻像素上、右边那个占多少权重。
// 目标是「像素中心对齐」：src = (dst+0.5)*srcLen/dstLen - 0.5，
// 整体乘 2*dstLen 化成整数，避免浮点。
func taps(srcLen, dstLen int) (i0, i1, w1 []int) {
	i0 = make([]int, dstLen)
	i1 = make([]int, dstLen)
	w1 = make([]int, dstLen)
	for d := 0; d < dstLen; d++ {
		num := (2*d+1)*srcLen - dstLen
		i := num / (2 * dstLen)
		f := num % (2 * dstLen) * 256 / (2 * dstLen)
		if i < 0 {
			i, f = 0, 0
		}
		if i >= srcLen-1 {
			i, f = srcLen-1, 0
		}
		i0[d], w1[d] = i, f
		i1[d] = i + 1
		if i1[d] >= srcLen {
			i1[d] = srcLen - 1
		}
	}
	return
}

func decodeCover(data []byte) (image.Image, error) {
	if len(data) > 12 && string(data[4:8]) == "ftyp" {
		brand := string(data[8:12])
		if brand == "heic" || brand == "heix" || brand == "mif1" || brand == "msf1" || brand == "hevc" {
			return heic.Decode(bytes.NewReader(data))
		}
	}
	return decodeStdImage(data)
}

func decodeStdImage(data []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}
