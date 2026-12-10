package account

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/beilunyang/openhongguo/sdk/model"
)

// deviceProfile 是匿名设备档案里账号请求需要的部分。
// 档案由 SDK 注册匿名设备时写入，账号请求复用同一台"手机"的身份。
type deviceProfile struct {
	CDID      string        `json:"cdid"`
	OpenUDID  string        `json:"openudid"`
	DeviceID  string        `json:"device_id_str"`
	InstallID string        `json:"install_id_str"`
	Device    *model.Device `json:"device"`
}

func readDeviceProfile(path string) deviceProfile {
	var p deviceProfile
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return p
	}
	_ = json.Unmarshal(b, &p)
	if p.Device == nil {
		p.Device = &model.Device{}
	}
	return p
}

// Account 是登录成功的账号：cookie 串 + 资料。
type Account struct {
	Cookie  string `json:"cookie"`
	Name    string `json:"name"`
	Avatar  string `json:"avatar"`
	UserID  string `json:"user_id"`
	SavedAt int64  `json:"saved_at"`
}

// Manager 管登录态的落盘与云端调用。进程内单例。
type Manager struct {
	mu    sync.Mutex
	path  string
	cloud *CloudClient
	acc   *Account
	// lastPush 记录每部剧最近一次进度上报时间，限流用。
	lastPush map[string]int64
	// logger 由 server 注入；nil 时静默。
	logger func(format string, args ...any)
}

func NewManager(profilePath, accountPath string) *Manager {
	return &Manager{
		path:     accountPath,
		cloud:    NewCloudClient(readDeviceProfile(profilePath)),
		lastPush: map[string]int64{},
	}
}

// Load 读回上次的登录态。
func (m *Manager) Load() {
	if m == nil {
		return
	}
	b, err := os.ReadFile(m.path)
	if err != nil {
		return
	}
	var acc Account
	if json.Unmarshal(b, &acc) == nil && acc.Cookie != "" {
		m.acc = &acc
	}
}

// Current 返回当前登录的账号；未登录返回 nil。
func (m *Manager) Current() *Account {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.acc
}

func (m *Manager) save() {
	if m == nil {
		return
	}
	m.mu.Lock()
	acc := m.acc
	m.mu.Unlock()
	if acc == nil {
		return
	}
	b, err := json.Marshal(acc)
	if err != nil {
		return
	}
	os.MkdirAll(filepath.Dir(m.path), 0o755)
	tmp := m.path + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, m.path)
	}
}

// Login 保存登录成功的账号，并查一次云端资料确认会话可用。
// 昵称优先取云端 profile 的 user_name：passport 账号接口对部分账号
// 只回「用户5846275191403」这种占位名，真实昵称在阅读侧。
func (m *Manager) Login(ctx context.Context, cookie, name, avatar string) (*Account, error) {
	prof, err := m.cloud.Profile(ctx, cookie)
	if err != nil {
		return nil, err
	}
	if isPlaceholderName(name) && prof.Nickname != "" {
		name = prof.Nickname
	}
	m.mu.Lock()
	m.acc = &Account{
		Cookie:  cookie,
		Name:    name,
		Avatar:  avatar,
		UserID:  prof.UserID,
		SavedAt: time.Now().Unix(),
	}
	acc := m.acc
	m.mu.Unlock()
	m.save()
	return acc, nil
}

// isPlaceholderName 识别 passport 的占位昵称（「用户」+数字）。
func isPlaceholderName(name string) bool {
	return strings.HasPrefix(strings.TrimSpace(name), "用户")
}

// Rename 修正已存账号的昵称（云端 profile 补到真实昵称时）。
func (m *Manager) Rename(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.acc != nil {
		m.acc.Name = name
	}
	m.save()
}

// Logout 清掉登录态（云端数据不动，本地追剧历史保留）。
func (m *Manager) Logout() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.acc = nil
	m.lastPush = map[string]int64{}
	m.mu.Unlock()
	os.Remove(m.path)
}

// SetFavorite 把本地追剧操作推到云端。失败只记日志——
// 本地数据已经落盘，下次同步会再试。
func (m *Manager) SetFavorite(ctx context.Context, seriesID string, add bool) {
	if m == nil || m.Current() == nil {
		return
	}
	go func() {
		// bookshelf update 官方语义是"不重试"，失败由调用方回读确认。
		if err := m.cloud.SetFavorite(context.Background(), m.cookieOf(), seriesID, add); err != nil {
			m.logf("云端追剧同步失败：%v", err)
		}
	}()
}

func (m *Manager) PushProgress(ctx context.Context, p CloudProgress, epCount int, force bool) {
	if m == nil || m.Current() == nil {
		return
	}
	// 播放中每几秒就存一次进度，云端按 30 秒一报限流，避免刷接口。
	if !force {
		m.mu.Lock()
		last, ok := m.lastPush[p.SeriesID]
		now := time.Now().Unix()
		if ok && now-last < 30 {
			m.mu.Unlock()
			return
		}
		m.lastPush[p.SeriesID] = now
		m.mu.Unlock()
	}
	go func() {
		if err := m.cloud.UploadProgress(context.Background(), m.cookieOf(), p, epCount); err != nil {
			m.logf("云端进度上报失败：%v", err)
		}
	}()
}

func (m *Manager) cookieOf() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.acc == nil {
		return ""
	}
	return m.acc.Cookie
}

// Syncable 判断当前是否已登录。
func (m *Manager) Syncable() bool {
	return m != nil && m.Current() != nil
}

// Cloud 暴露云端客户端，供 server 拉取数据。
func (m *Manager) Cloud() *CloudClient {
	if m == nil {
		return nil
	}
	return m.cloud
}

// SetLogger 注入日志函数：云端调用的失败只写日志，不打扰界面。
func (m *Manager) SetLogger(f func(format string, args ...any)) {
	m.logger = f
}

func (m *Manager) logf(format string, args ...any) {
	if m.logger != nil {
		m.logger(format, args...)
	}
}
