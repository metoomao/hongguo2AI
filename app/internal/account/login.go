// Package account 提供红果账号登录（官网 passport 扫码 / 短信）与云端数据同步。
//
// 登录走红果官网 hongguoduanju.com 的 passport web 接口（aid=513755），
// 与红果 App、抖音同账号体系；登录成功后拿到 session cookies，
// 之后云端请求带上 Cookie + 设备签名（X-Argus/X-Gorgon/X-Medusa）。
package account

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	hgqrcode "github.com/skip2/go-qrcode"
	tuotoo "github.com/tuotoo/qrcode"
)

const passportBase = "https://hongguoduanju.com"

const webUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

// passportParams 是 passport web 接口的固定查询参数。
func passportParams(m map[string]string) url.Values {
	p := url.Values{}
	p.Set("aid", "513755")
	p.Set("passport_jssdk_version", "3.4.10")
	p.Set("passport_jssdk_type", "normal")
	p.Set("account_sdk_source", "web")
	p.Set("is_from_ttaccountsdk", "1")
	p.Set("language", "zh")
	for k, v := range m {
		p.Set(k, v)
	}
	return p
}

// LoginSession 是一次登录流程的状态：二维码 token、累积的 cookie、短信上下文。
// 一次登录对应一个实例；二维码轮询与短信验证共用同一份 cookie。
type LoginSession struct {
	token   string
	mobile  string
	sent    bool
	cookies map[string]cookieVal
	client  *http.Client
}

type cookieVal struct {
	value   string
	expires time.Time
}

func NewLoginSession() *LoginSession {
	return &LoginSession{
		cookies: map[string]cookieVal{},
		// passport 跳转链可能多跳，给足时间。
		client: &http.Client{Timeout: 20 * time.Second},
	}
}

func (s *LoginSession) applyCookies(resp *http.Response) {
	for _, c := range resp.Cookies() {
		if c.Name == "" || c.Value == "" {
			continue
		}
		expires := c.Expires
		if expires.IsZero() {
			expires = time.Now().Add(30 * 24 * time.Hour)
		}
		if expires.Before(time.Now()) {
			delete(s.cookies, c.Name)
			continue
		}
		s.cookies[c.Name] = cookieVal{value: c.Value, expires: expires}
	}
}

// cookieHeader 拼出当前 cookie 串（只带还活着的）。
func (s *LoginSession) cookieHeader() string {
	var parts []string
	now := time.Now()
	for name, c := range s.cookies {
		if c.expires.After(now) {
			parts = append(parts, name+"="+c.value)
		}
	}
	return strings.Join(parts, "; ")
}

func (s *LoginSession) get(ctx context.Context, path string, params map[string]string) (int, []byte, error) {
	u := passportBase + path
	if q := passportParams(params); len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", webUA)
	req.Header.Set("Referer", passportBase+"/")
	req.Header.Set("Origin", passportBase)
	req.Header.Set("Accept", "application/json, text/javascript")
	if csrf, ok := s.cookies["passport_csrf_token"]; ok {
		req.Header.Set("x-tt-passport-csrf-token", csrf.value)
	}
	req.Header.Set("Cookie", s.cookieHeader())
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	s.applyCookies(resp)
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, body, err
}

// QR 发起扫码登录：拿二维码与 token。二维码内容是 data:image/png;base64,...。
// Copywriting 是官网下发的登录提示（如「请使用抖音 App 扫码」），原样透给界面。
func (s *LoginSession) QR(ctx context.Context) (token string, img string, expiresIn int, copywriting string, err error) {
	// 先访问一次官网首页攒 cookie（ttwid 等）：不带 cookie 请求 get_qrcode
	// 拿到的是退化码（qr_source_aid 为空、码里没有 token），红果 App 不认。
	if err := s.prime(ctx); err != nil {
		return "", "", 0, "", err
	}
	code, body, err := s.get(ctx, "/passport/web/get_qrcode/", map[string]string{"next": passportBase + "/"})
	if err != nil {
		return "", "", 0, "", err
	}
	if code != 200 {
		return "", "", 0, "", fmt.Errorf("官网登录服务异常（HTTP %d）", code)
	}
	var env struct {
		Message string `json:"message"`
		Data    struct {
			Token       string `json:"token"`
			Qrcode      string `json:"qrcode"`
			ExpireTime  int64  `json:"expire_time"`
			Copywriting string `json:"copywriting"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", "", 0, "", fmt.Errorf("官网登录返回格式异常")
	}
	if env.Data.Token == "" || env.Message != "success" {
		return "", "", 0, "", fmt.Errorf("官网登录失败：%s", env.Message)
	}
	s.token = env.Data.Token
	forgedImg := forgeForHongguo(env.Data.Qrcode)
	encoded := forgedImg
	expiresIn = int(env.Data.ExpireTime)
	if expiresIn > 600 {
		expiresIn = 600
	}
	if expiresIn <= 0 {
		expiresIn = 180
	}
	return s.token, encoded, expiresIn, env.Data.Copywriting, nil
}

// forgeForHongguo 把官网二维码的内容改成红果 App 认的形态：
// qr_source_aid 换成红果（8662）、补 outSideAppName=红果短剧，
// 再用同样参数重新编码一张码。不改的话红果 App 扫码器不认，
// 状态会永远停在「等待扫码」。
func forgeForHongguo(dataURL string) string {
	if i := strings.Index(dataURL, "base64,"); i >= 0 {
		dataURL = dataURL[i+len("base64,"):]
	}
	raw, err := base64.StdEncoding.DecodeString(dataURL)
	if err != nil {
		return "data:image/png;base64," + dataURL
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return "data:image/png;base64," + dataURL
	}
	matrix, err := tuotoo.DecodeImg(img)
	if err != nil || matrix == nil || matrix.Content == "" {
		return "data:image/png;base64," + dataURL
	}
	u, err := url.Parse(matrix.Content)
	if err != nil {
		return "data:image/png;base64," + dataURL
	}
	q := u.Query()
	if q.Get("qr_source_aid") != "" {
		q.Set("qr_source_aid", "8662")
	}
	q.Set("outSideAppName", "红果短剧")
	u.RawQuery = q.Encode()
	forged, err := hgqrcode.New(u.String(), hgqrcode.Medium)
	if err != nil {
		return "data:image/png;base64," + dataURL
	}
	pngBytes, err := forged.PNG(256)
	if err != nil {
		return "data:image/png;base64," + dataURL
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
}

// prime 访问官网首页，累积 ttwid 等基础 cookie。
func (s *LoginSession) prime(ctx context.Context) error {
	code, _, err := s.get(ctx, "/", nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("官网首页访问异常（HTTP %d）", code)
	}
	return nil
}

// Poll 轮询扫码状态。返回 "pending"/"confirmed"/"expired"。
// confirmed 时会走完官方的确认跳转、把登录态 cookie 收进会话。
func (s *LoginSession) Poll(ctx context.Context) (string, error) {
	if s.token == "" {
		return "pending", fmt.Errorf("请先获取二维码")
	}
	code, body, err := s.get(ctx, "/passport/web/check_qrconnect/", map[string]string{
		"next":  passportBase + "/",
		"token": s.token,
	})
	if err != nil {
		return "pending", err
	}
	if code != 200 {
		return "expired", fmt.Errorf("官网登录服务异常（HTTP %d）", code)
	}
	var env struct {
		Message string `json:"message"`
		Data    struct {
			Status       string `json:"status"`
			RedirectURL  string `json:"redirect_url"`
			ErrorMessage string `json:"description"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || env.Message != "success" {
		return "expired", fmt.Errorf("官网登录返回格式异常")
	}
	switch env.Data.Status {
	case "5", "expired":
		return "expired", nil
	case "3", "confirmed":
		if env.Data.RedirectURL != "" {
			if err := s.finishRedirect(ctx, env.Data.RedirectURL); err != nil {
				return "pending", err
			}
		}
		return "confirmed", nil
	}
	return "pending", nil
}

// finishRedirect 走完官方确认跳转（只跟 hongguoduanju.com 的 HTTPS 跳转），
// 沿途累积 Set-Cookie。
func (s *LoginSession) finishRedirect(ctx context.Context, start string) error {
	u, err := url.Parse(start)
	if err != nil || u.Scheme != "https" || u.Host != "hongguoduanju.com" {
		return fmt.Errorf("登录确认跳转到不支持的站点")
	}
	for i := 0; i < 5; i++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", webUA)
		req.Header.Set("Referer", passportBase+"/")
		resp, err := s.client.Do(req)
		if err != nil {
			return err
		}
		s.applyCookies(resp)
		loc := resp.Header.Get("Location")
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if loc == "" {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			return fmt.Errorf("登录确认失败（HTTP %d）", resp.StatusCode)
		}
		next, err := url.Parse(loc)
		if err != nil {
			return err
		}
		u = next
		if u.Host != "hongguoduanju.com" || u.Scheme != "https" {
			return fmt.Errorf("登录确认跳转到不支持的站点")
		}
	}
	return fmt.Errorf("登录确认跳转次数过多")
}

// mix 是官方网页登录对手机号/验证码做的混淆：每字节异或 5 后十六进制串接。
func mix(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteString(fmt.Sprintf("%02x", s[i]^5))
	}
	return b.String()
}

func (s *LoginSession) postForm(ctx context.Context, path string, data map[string]string) (int, []byte, error) {
	form := url.Values{}
	for k, v := range data {
		form.Set(k, v)
	}
	u := passportBase + path
	if q := passportParams(nil); len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", webUA)
	req.Header.Set("Referer", passportBase+"/")
	req.Header.Set("Origin", passportBase)
	req.Header.Set("Accept", "application/json, text/javascript")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if csrf, ok := s.cookies["passport_csrf_token"]; ok {
		req.Header.Set("x-tt-passport-csrf-token", csrf.value)
	}
	req.Header.Set("Cookie", s.cookieHeader())
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	s.applyCookies(resp)
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, body, err
}

func checkLoginReply(body []byte) (int, string, error) {
	var env struct {
		Message string `json:"message"`
		Data    struct {
			ErrorCode int    `json:"error_code"`
			Desc      string `json:"description"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return 0, "", fmt.Errorf("官网登录返回格式异常")
	}
	if env.Message != "success" {
		msg := env.Data.Desc
		if msg == "" {
			msg = "官网登录失败"
		}
		return env.Data.ErrorCode, msg, fmt.Errorf("%s（错误码 %d）", msg, env.Data.ErrorCode)
	}
	return 0, "", nil
}

// SendCode 发送短信验证码。手机号带 +86 或裸号都行。

// VerifyCode 用短信验证码完成登录，返回账号凭据（cookie 串）。

// credentials 收割登录态 cookie 串（sessionid / sessionid_ss 等）。
func (s *LoginSession) Credentials() (string, error) {
	// 云端签名调用要带完整登录态（sessionid / ttwid / store_region 等都算），
	// 只挑几个名字会漏掉 ttwid，接口按设备识别时会当成未登录。
	var parts []string
	for name, c := range s.cookies {
		if c.expires.After(time.Now()) {
			parts = append(parts, name+"="+c.value)
		}
	}
	if !strings.Contains(strings.Join(parts, "; "), "sessionid") {
		return "", fmt.Errorf("官网尚未下发登录态，请先在手机确认")
	}
	return strings.Join(parts, "; "), nil
}

// AccountInfo 是 passport 的账号资料（昵称、头像）。
type AccountInfo struct {
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
}

// FetchInfo 用登录态 cookie 查一次 passport 账号资料。
func FetchInfo(ctx context.Context, cookie string) (*AccountInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, passportBase+"/passport/account/info/v2/", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", webUA)
	req.Header.Set("Referer", passportBase+"/")
	req.Header.Set("Cookie", cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var env struct {
		Data struct {
			Name       string `json:"name"`
			ScreenName string `json:"screen_name"`
			Avatar     string `json:"avatar_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("账号资料返回格式异常")
	}
	name := env.Data.Name
	if name == "" {
		name = env.Data.ScreenName
	}
	if name == "" {
		return nil, fmt.Errorf("官网登录成功但没拿到昵称")
	}
	return &AccountInfo{Name: name, Avatar: env.Data.Avatar}, nil
}
