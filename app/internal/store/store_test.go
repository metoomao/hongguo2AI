package store

import (
	"os"
	"path/filepath"
	"testing"
)

// 音量拖到 0 必须能存住：以前 SetSettings 只认 volume > 0，
// 拖到静音再重开程序，声音又自己回来了。
func TestVolumeZeroPersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data.json")

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Settings().Volume; got != 0.9 {
		t.Fatalf("默认音量 = %v, 想要 0.9", got)
	}

	s.SetSettings(Settings{Volume: 0, Muted: true})

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.Settings().Volume; got != 0 {
		t.Fatalf("重开后音量 = %v, 想要 0", got)
	}
	if !s2.Settings().Muted {
		t.Fatal("重开后静音状态丢了")
	}
}

func TestVolumeRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.json")
	s, _ := Open(path)
	s.SetSettings(Settings{Volume: 0.35, Muted: false})

	s2, _ := Open(path)
	if got := s2.Settings().Volume; got != 0.35 {
		t.Fatalf("重开后音量 = %v, 想要 0.35", got)
	}
	if s2.Settings().Muted {
		t.Fatal("不该是静音")
	}
}

// 老配置文件里根本没有 volume 字段：解出来是 0，不能当成「用户要静音」。
func TestOldConfigGetsDefaultVolume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.json")
	old := `{"settings":{"quality":"720p","auto_next":true,"cache_mb":4096,"speed":1}}`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Settings().Volume; got != 0.9 {
		t.Fatalf("旧配置音量 = %v, 想要补成 0.9", got)
	}
}
