package native

import (
	"os"
	"strings"
	"testing"
)

func TestCompareVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2.5.55.0", "2.1.451.0", 1},
		{"2.1.451.0", "2.5.55.0", -1},
		{"2.1.451.0", "2.1.451", 0},
		{"2.4.170.0", "2.5.55.0", -1},
		{"", "0.0.0.1", -1},
	}
	for _, c := range cases {
		if got := compareVersion(c.a, c.b); got != c.want {
			t.Errorf("compareVersion(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestPsQuote(t *testing.T) {
	got := psQuote(`C:\a'b\c.appx`)
	if got != `'C:\a''b\c.appx'` {
		t.Fatalf("psQuote = %s", got)
	}
}

func TestClassifyAppxError(t *testing.T) {
	cases := []struct{ in, code string }{
		{"HRESULT 0x80073CFF: 要安装此应用，需要开发人员许可证", "0x80073CFF"},
		{"HRESULT 0x80073d06: 已安装更高版本", "0x80073D06"},
		{"junk", ""},
	}
	for _, c := range cases {
		code, msg := classifyAppxError(c.in)
		if code != c.code {
			t.Errorf("code=%q want %q", code, c.code)
		}
		if c.code != "" && msg == "" {
			t.Errorf("code %s 没有对应中文说明", c.code)
		}
	}
}

// 用发行目录里的离线包验证版本解析。没有包就跳过。
func TestAppxVersion(t *testing.T) {
	p := os.Getenv("HG_HEVC_APPX")
	if p == "" {
		t.Skip("未设置 HG_HEVC_APPX")
	}
	v := appxVersion(p)
	if v == "" {
		t.Fatalf("读不到 %s 的版本", p)
	}
	if !strings.HasPrefix(v, "2.") {
		t.Fatalf("版本可疑: %s", v)
	}
	t.Logf("appx 版本 = %s", v)
}
