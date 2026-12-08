package media

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"testing"
)

// mkBox 拼一个顶层盒子：4 字节大小 + 4 字节类型 + 内容。
func mkBox(typ string, payload int) []byte {
	b := make([]byte, 8+payload)
	binary.BigEndian.PutUint32(b[:4], uint32(len(b)))
	copy(b[4:8], typ)
	return b
}

// mkMP4 造一个「ftyp + moov + mdat」的最小 MP4，总长 total。
func mkMP4(t *testing.T, total int64) []byte {
	t.Helper()
	ftyp := mkBox("ftyp", 12)
	moov := mkBox("moov", 64)
	rest := int(total) - len(ftyp) - len(moov)
	if rest < 8 {
		t.Fatalf("total 太小: %d", total)
	}
	file := append(append([]byte{}, ftyp...), moov...)
	file = append(file, mkBox("mdat", rest-8)...)
	if int64(len(file)) != total {
		t.Fatalf("构造长度 %d != %d", len(file), total)
	}
	return file
}

func TestMP4TruncatedDetectsCutMdat(t *testing.T) {
	dir := t.TempDir()
	full := mkMP4(t, 3<<20)

	okPath := dir + "/ok.mp4"
	if err := os.WriteFile(okPath, full, 0o644); err != nil {
		t.Fatal(err)
	}
	if trunc, bad := mp4Truncated(okPath); trunc || bad {
		t.Fatalf("完整文件被判成 trunc=%v bad=%v", trunc, bad)
	}

	// 砍掉最后 1MB，模拟下载到一半被打断（它和第 1 集那个 16MB 的文件一样：
	// ftyp/moov 都完好，只有 mdat 的声明大小超出实际长度）。
	cutPath := dir + "/cut.mp4"
	if err := os.WriteFile(cutPath, full[:len(full)-(1<<20)], 0o644); err != nil {
		t.Fatal(err)
	}
	if trunc, bad := mp4Truncated(cutPath); !trunc || bad {
		t.Fatalf("截断文件应为 trunc=true bad=false，实际 trunc=%v bad=%v", trunc, bad)
	}
}

// 截断的缓存不能算「旧版整文件缓存」直接拿去播——这正是
// 「第 1 集播到一半自己跳下一集」的根因。也不能删，要留着续传。
func TestCacheCompleteRejectsTruncatedFile(t *testing.T) {
	m := New(t.TempDir(), nil, 0)
	key := "e1_1080p"
	full := mkMP4(t, 4<<20)
	if err := os.WriteFile(m.path(key), full[:3<<20], 0o644); err != nil {
		t.Fatal(err)
	}
	if m.cacheComplete(key) {
		t.Fatal("截断文件被当成了完整缓存")
	}
	if _, err := os.Stat(m.path(key)); err != nil {
		t.Fatal("截断文件不该被删，应该留着续传")
	}
	if _, ok := m.Cached(key); ok {
		t.Fatal("Cached 不该命中截断文件")
	}
}

func TestCacheCompleteAcceptsWholeFile(t *testing.T) {
	m := New(t.TempDir(), nil, 0)
	key := "e2_720p"
	if err := os.WriteFile(m.path(key), mkMP4(t, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if !m.cacheComplete(key) {
		t.Fatal("完整文件没被认成缓存")
	}
}

// 接管半截文件：已写满的整块记成已完成，含 moov 的那块留着重下，
// 这样重播时只补剩下的部分，不用把已经下好的十几 MB 丢掉。
func TestAdoptPartialRebuildsBitmap(t *testing.T) {
	m := New(t.TempDir(), nil, 0)
	const total = 10 << 20
	key := "e3_1080p"
	// 3MB 已落盘（3 个整块），moov 落在块 0
	if err := os.WriteFile(m.path(key), mkMP4(t, 3<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := &streamPlan{key: key, total: total, moov: []byte("x"), moovStart: 28, moovEnd: 100}
	plan.total = total

	m.adoptPartial(plan)

	data, err := os.ReadFile(m.metaPath(key))
	if err != nil {
		t.Fatalf("没有写出位图: %v", err)
	}
	var sm streamMeta
	if json.Unmarshal(data, &sm) != nil {
		t.Fatal("位图不是合法 JSON")
	}
	if sm.Size != total || len(sm.Blocks) != numBlocks(total) {
		t.Fatalf("位图尺寸不对: size=%d blocks=%d", sm.Size, len(sm.Blocks))
	}
	if sm.covered(0) {
		t.Fatal("含 moov 的块不该被认作已完成")
	}
	for i := int64(1); i <= 2; i++ {
		if !sm.covered(i) {
			t.Fatalf("块 %d 应该被接管", i)
		}
	}
	if sm.covered(3) {
		t.Fatal("块 3 还没下到，不该被标记")
	}
}
