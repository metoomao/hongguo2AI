package account

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	hgqrcode "github.com/skip2/go-qrcode"
	tuotoo "github.com/tuotoo/qrcode"
)

// OfficialProxy 把官网的登录链路反代到本地：SPA 页面本身从官网直链加载
// （静态资源都在 CDN 上，不需要代理），只有 /passport/* 的 XHR 走本地——
// 登录态 cookie 由本地改写后落在 127.0.0.1 上，登录完成即被收割。
//
// 与整站反代的区别：只碰 passport 域名的少量接口，不改写 HTML、不注入脚本，
// 误报面最小。
//
// 三个职责：
//  1. /passport/web/get_qrcode 的响应里，二维码内容伪造为红果形态
//     （qr_source_aid=8662）——官网按浏览器 TLS 发的真码才认红果 App 扫。
//  2. Set-Cookie 剥 Secure/HttpOnly/Domain——否则 cookie 落不到本地域上。
//  3. 根路径返回官网首页（剥 X-Frame-Options，供 iframe 嵌入）。
type OfficialProxy struct {
	acc      *Manager
	authPath string
	proxy    *httputil.ReverseProxy
}

// NewOfficialProxy 创建官网登录反代。
func NewOfficialProxy(acc *Manager, upstream string) (*OfficialProxy, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, err
	}
	p := &OfficialProxy{acc: acc, authPath: "/__hg_auth"}
	p.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			pr.Out.Host = u.Host
			pr.Out.Header.Set("Accept-Encoding", "identity")
			pr.Out.Header.Set("User-Agent", pr.In.Header.Get("User-Agent"))
		},
		ModifyResponse: p.modify,
	}
	return p, nil
}

// modify 改写出站响应：伪造二维码、剥 cookie 限制、剥 iframe 禁令。
func (p *OfficialProxy) modify(resp *http.Response) error {
	harvest := ""
	for i, sc := range resp.Header.Values("Set-Cookie") {
		cleaned := cleanSetCookie(sc)
		resp.Header["Set-Cookie"][i] = cleaned
		// 登录完成的标志：sessionid 落下来了。收割整组 cookie。
		if strings.Contains(sc, "sessionid=") && harvest == "" {
			harvest = harvestCookies(resp.Header.Values("Set-Cookie"))
		}
	}
	if harvest != "" {
		go p.harvest(harvest)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		// get_qrcode 的 JSON 里带二维码图片，伪造红果形态。
		if resp.Request.URL.Path == "/passport/web/get_qrcode/" {
			p.forgeQrcode(resp)
		}
		return nil
	}
	// 根文档：剥掉 iframe 禁令，其余原样。
	resp.Header.Del("X-Frame-Options")
	resp.Header.Del("Content-Security-Policy")
	return nil
}

// forgeQrcode 把 get_qrcode 响应里的二维码内容改成红果 App 认的形态。
func (p *OfficialProxy) forgeQrcode(resp *http.Response) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return
	}
	resp.Body.Close()
	var env struct {
		Data struct {
			Qrcode string `json:"qrcode"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil || !strings.HasPrefix(env.Data.Qrcode, "data:image/png;base64,") {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return
	}
	forged := forgeQRContent(env.Data.Qrcode)
	if forged == "" {
		// 伪造失败就原样放行，真码至少抖音 App 还能扫。
		forged = env.Data.Qrcode
	}
	env.Data.Qrcode = forged
	out, err := json.Marshal(env)
	if err != nil {
		return
	}
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Length", fmt.Sprint(len(out)))
}

// forgeQRContent 解码二维码 → 改 qr_source_aid 为红果 → 重新编码。
func forgeQRContent(dataURL string) string {
	b64 := dataURL[len("data:image/png;base64,"):]
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return ""
	}
	img, err := decodePNG(raw)
	if err != nil {
		return ""
	}
	matrix, err := tuotoo.DecodeImg(img)
	if err != nil || matrix == nil || matrix.Content == "" {
		return ""
	}
	u, err := url.Parse(matrix.Content)
	if err != nil {
		return ""
	}
	q := u.Query()
	if q.Get("qr_source_aid") != "" {
		q.Set("qr_source_aid", "8662")
	}
	q.Set("outSideAppName", "红果短剧")
	u.RawQuery = q.Encode()
	forged, err := hgqrcode.New(u.String(), hgqrcode.Medium)
	if err != nil {
		return ""
	}
	pngBytes, err := forged.PNG(256)
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
}

func decodePNG(raw []byte) (image.Image, error) {
	return png.Decode(bytes.NewReader(raw))
}

// harvestCookies 从 Set-Cookie 头里拼出完整 cookie 串。
func harvestCookies(setCookies []string) string {
	var parts []string
	seen := map[string]bool{}
	for _, sc := range setCookies {
		name, value, ok := strings.Cut(sc, "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if i := strings.Index(value, ";"); i >= 0 {
			value = value[:i]
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		parts = append(parts, name+"="+value)
	}
	return strings.Join(parts, "; ")
}

// harvest 收割登录态：查一次账号资料并保存，界面轮询 /api/account/me 感知。
func (p *OfficialProxy) harvest(cookie string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	info, err := FetchInfo(ctx, cookie)
	if err != nil {
		return
	}
	_, _ = p.acc.Login(ctx, cookie, info.Name, info.Avatar)
}

// cleanSetCookie 剥掉让浏览器拒收或不可读的属性。
func cleanSetCookie(v string) string {
	for _, flag := range []string{" Secure", "; Secure", " HttpOnly", "; HttpOnly", " SameSite=None", "; SameSite=None"} {
		v = strings.ReplaceAll(v, flag, "")
	}
	if i := strings.Index(v, "; Domain="); i >= 0 {
		if j := strings.Index(v[i:], ";"); j >= 0 {
			v = v[:i] + v[i+1+j:]
		} else {
			v = v[:i]
		}
	}
	return strings.TrimRight(v, ";")
}

// ServeHTTP 提供整站反代；登录态收割在 modify 里被动完成。
func (p *OfficialProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.proxy.ServeHTTP(w, r)
}
