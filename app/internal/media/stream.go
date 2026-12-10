package media

// 流式解密代理：不解密整个文件再落盘，而是把 CDN 上的加密 MP4
// 当成"虚拟的明文文件"按字节范围（Range）按需提供。
//
// 原理：cenc.Normalize 刻意保持盒子总长不变，所以解密后的文件与
// 加密源文件长度一致、盒子偏移一致，只有两类字节不同：
//  1. moov 内的加密元数据（senc/saiz/saio/pssh/stsd）→ 用 Normalize
//     改写过的 moov 副本替代；
//  2. mdat 里的加密样本 → 按样本表（offset/size/IV）逐样本 CTR 解密。
//
// 其余字节原样透传。解密结果按 1MB 块写入磁盘缓存文件（key.mp4），
// 位图记录在 key.mp4.meta；块齐了就是一份普通的明文缓存，后续
// 直接走文件服务。这样浏览器点开即播、可拖进度条，下载与解密
// 都只在播放真正需要时发生。

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hongguo-pc/internal/cenc"

	"github.com/beilunyang/openhongguo/sdk/model"
)

const (
	streamBlockSize = int64(1 << 20)  // 缓存块 1MB
	streamMaxWindow = int64(8 << 20)  // 单次 CDN 拉取窗口上限 8MB
	streamMaxGap    = int64(1 << 20)  // 相邻任务间隔 ≤1MB 才合并
	streamMoovCap   = int64(32 << 20) // moov 大小安全上限
	streamUA        = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124 Safari/537.36"

	// 首段只补 2MB 就开口说话：这几百毫秒决定用户看到「正在取片…」多久。
	// 之后每段 8MB，减少 CDN 往返，一次能顶几十秒播放。
	streamFirstSpan = int64(2 << 20)
	streamNextSpan  = int64(8 << 20)

	// 单轮补块的总时限。补块是「持锁 + 网络拉取」，CDN 半路不回包时
	// 没有时限就一直攥着锁，同一集的拖动、续播全部排在后面。
	streamFillTimeout = 25 * time.Second
)

// streamPlan 描述一个分集的流式代理计划。
type streamPlan struct {
	key     string // 缓存键
	eid     string
	quality string // 请求时指定的清晰度（pickStream 用）

	url, backup string
	total       int64

	// 加密流才有：Normalize 改写后的 moov 字节与其在文件中的区间
	moov               []byte
	moovStart, moovEnd int64
	samples            []cenc.Sample
	contentKey         []byte

	duration int

	// 补块串行化与「最新请求优先」：拖进度条会同时产生好几轮补块，
	// 旧连接（浏览器已经放弃）的补块却还按老位置 8MB 地拉，新位置只能
	// 排队等它，看起来就是点了进度条半天不动。新的补块和正在补的区间
	// 不重叠时把上一轮取消掉，锁会立刻让给新请求。
	fillMu       sync.Mutex
	fillGen      uint64
	fillStop     context.CancelFunc
	fillS, fillE int64
}

// beginFill 登记一轮新的补块，返回自己的序号供 endFill 清理。
func (p *streamPlan) beginFill(cancel context.CancelFunc, s, e int64) uint64 {
	p.fillMu.Lock()
	defer p.fillMu.Unlock()
	// 只在区间不重叠时顶掉：同一段数据等它补完即可，取消重拉反而更慢。
	if p.fillStop != nil && (e < p.fillS || s > p.fillE) {
		p.fillStop()
	}
	p.fillGen++
	p.fillStop = cancel
	p.fillS, p.fillE = s, e
	return p.fillGen
}

func (p *streamPlan) endFill(gen uint64) {
	p.fillMu.Lock()
	if p.fillGen == gen {
		p.fillStop = nil
	}
	p.fillMu.Unlock()
}

// streamMeta 是磁盘缓存位图：Blocks[i] == '1' 表示第 i 块已完整落盘。
// JSON 里编码为 base64 字符串。
type streamMeta struct {
	Size   int64  `json:"size"`
	Blocks []byte `json:"blocks"`
}

func numBlocks(total int64) int {
	return int((total + streamBlockSize - 1) / streamBlockSize)
}

func (sm *streamMeta) covered(b int64) bool {
	return b >= 0 && int(b) < len(sm.Blocks) && sm.Blocks[b] == '1'
}

func (sm *streamMeta) set(b int64) {
	if int(b) < len(sm.Blocks) {
		sm.Blocks[b] = '1'
	}
}

// buildPlan 解析播放地址并构造流式代理计划。明文流不需要 moov，纯透传。
func (m *Manager) buildPlan(ctx context.Context, eid, quality string) (*streamPlan, error) {
	pb, err := m.hg.Resolve(ctx, eid)
	if err != nil || pb == nil || len(pb.Streams) == 0 {
		return nil, fmt.Errorf("解析播放地址失败: %v", err)
	}
	st, ok := pickStream(pb.Streams, quality)
	if !ok {
		return nil, errors.New("没有可用的清晰度")
	}
	plan := &streamPlan{
		key:      Key(eid, quality),
		eid:      eid,
		quality:  quality,
		url:      st.URL,
		backup:   st.BackupURL,
		total:    st.Size,
		duration: pb.Duration,
	}
	if plan.total <= 0 {
		total, perr := m.probeTotal(ctx, plan)
		if perr != nil {
			return nil, perr
		}
		plan.total = total
	}
	if pb.Protected && pb.KeyHex != "" {
		kb, kerr := hex.DecodeString(pb.KeyHex)
		if kerr != nil {
			return nil, errors.New("密钥无效")
		}
		if lerr := m.locateMoov(ctx, plan); lerr != nil {
			return nil, lerr
		}
		moov, merr := m.fetchWindow(ctx, plan, plan.moovStart, plan.moovEnd-1)
		if merr != nil {
			return nil, fmt.Errorf("读取视频元数据失败: %v", merr)
		}
		samples, aerr := cenc.Analyze(moov)
		if aerr != nil {
			return nil, fmt.Errorf("解析样本表失败: %v", aerr)
		}
		if len(samples) > 0 {
			plan.contentKey = kb
			plan.samples = samples
			plan.moov = moov
			cenc.Normalize(plan.moov) // 就地改写，长度不变
		}
		// 样本表为空说明内容实际未加密，按明文透传处理。
	}
	return plan, nil
}

// probeTotal 用 bytes=0-0 的 Range 请求从 Content-Range 里拿文件总长。
func (m *Manager) probeTotal(ctx context.Context, plan *streamPlan) (int64, error) {
	for _, u := range []string{plan.url, plan.backup} {
		if u == "" {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", streamUA)
		req.Header.Set("Range", "bytes=0-0")
		resp, err := m.client.Do(req)
		if err != nil {
			continue
		}
		cr := resp.Header.Get("Content-Range")
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		resp.Body.Close()
		if resp.StatusCode != 206 || !strings.Contains(cr, "/") {
			continue
		}
		if n, err := strconv.ParseInt(cr[strings.LastIndex(cr, "/")+1:], 10, 64); err == nil && n > 0 {
			return n, nil
		}
	}
	return 0, errors.New("无法探测文件大小")
}

// locateMoov 沿顶层 box 逐个跳读 box 头（每次只拉 16 字节），定位 moov。
// moov 在文件头还是文件尾都能处理。
func (m *Manager) locateMoov(ctx context.Context, plan *streamPlan) error {
	var pos int64
	for pos+8 <= plan.total {
		hdr, err := m.fetchWindow(ctx, plan, pos, pos+15)
		if err != nil {
			return err
		}
		if len(hdr) < 8 {
			return errors.New("box 头读取失败")
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		typ := string(hdr[4:8])
		hlen := int64(8)
		if size == 1 {
			if len(hdr) < 16 {
				return errors.New("box 头读取失败")
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
			hlen = 16
		} else if size == 0 {
			size = plan.total - pos
		}
		if size < hlen || pos+size > plan.total {
			return fmt.Errorf("box 结构异常 @%d", pos)
		}
		if typ == "moov" {
			if size > streamMoovCap {
				return fmt.Errorf("moov 过大 %d 字节", size)
			}
			plan.moovStart, plan.moovEnd = pos, pos+size
			return nil
		}
		pos += size
	}
	return errors.New("moov box not found")
}

// fetchWindow 按 Range 从 CDN 拉取 [start,end]（双端闭区间）的字节。
// 主备地址各重试一次；仍失败则重新解析播放地址（CDN 链接会过期）再试一轮。
func (m *Manager) fetchWindow(ctx context.Context, plan *streamPlan, start, end int64) ([]byte, error) {
	if start < 0 || end < start || end >= plan.total {
		return nil, fmt.Errorf("非法窗口 %d-%d", start, end)
	}
	buf, err := m.tryFetch(ctx, plan, start, end)
	if err == nil {
		return buf, nil
	}
	// 取消（客户端走了、拖动顶掉了、补块超时）不是链接失效，别再解析一遍
	// 播放地址——那既帮不上忙，还会让已经废弃的请求继续占着补块锁。
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if rerr := m.refreshPlan(ctx, plan); rerr != nil {
		return nil, err
	}
	return m.tryFetch(ctx, plan, start, end)
}

func (m *Manager) tryFetch(ctx context.Context, plan *streamPlan, start, end int64) ([]byte, error) {
	var lastErr error
	for _, u := range []string{plan.url, plan.backup} {
		if u == "" {
			continue
		}
		for attempt := 0; attempt < 2; attempt++ {
			req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
			if err != nil {
				lastErr = err
				break
			}
			req.Header.Set("User-Agent", streamUA)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
			resp, err := m.client.Do(req)
			if err != nil {
				lastErr = err
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(300 * time.Millisecond):
				}
				continue
			}
			if resp.StatusCode == 206 {
				buf, err := io.ReadAll(io.LimitReader(resp.Body, end-start+1))
				resp.Body.Close()
				if err == nil && int64(len(buf)) == end-start+1 {
					return buf, nil
				}
				lastErr = fmt.Errorf("CDN 返回不完整 %d/%d", len(buf), end-start+1)
			} else {
				io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				lastErr = fmt.Errorf("CDN 返回 %d", resp.StatusCode)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
	return nil, lastErr
}

// refreshPlan 重新解析播放地址，刷新主备 URL（旧链接过期时救场）。
func (m *Manager) refreshPlan(ctx context.Context, plan *streamPlan) error {
	rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pb, err := m.hg.Resolve(rctx, plan.eid)
	if err != nil || pb == nil || len(pb.Streams) == 0 {
		return fmt.Errorf("重新解析失败: %v", err)
	}
	st, ok := pickStream(pb.Streams, plan.quality)
	if !ok {
		return errors.New("重新解析后没有可用清晰度")
	}
	if st.URL != "" {
		plan.url, plan.backup = st.URL, st.BackupURL
		return nil
	}
	return errors.New("重新解析后地址为空")
}

// ServeMedia 对外提供媒体流：缓存完整直接给文件，否则走流式代理。
// 返回 false 表示 key 尚不可用（调用方回 404）。
func (m *Manager) ServeMedia(w http.ResponseWriter, r *http.Request, key string) bool {
	if p, ok := m.Cached(key); ok {
		f, err := os.Open(p)
		if err != nil {
			return false
		}
		defer f.Close()
		st, _ := f.Stat()
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, key+".mp4", st.ModTime(), f)
		return true
	}
	m.mu.Lock()
	plan := m.plans[key]
	m.mu.Unlock()
	if plan == nil {
		return false
	}
	m.serveStream(w, r, plan)
	return true
}

// adoptPartial 给「头部合法但没写完」的缓存文件重建块位图：
// 按 1MB 整块把已经落盘的部分认作已完成，剩下的从 CDN 接着补，
// 不用为了一集只差十几 MB 就把已经下好的部分整个丢掉重来。
//
// 含 moov 的块不认：那份 moov 必须是本程序 Normalize 改写过的版本，
// 老文件里那一段是什么样不能假设，重写 1MB 比播不出来划算。
func (m *Manager) adoptPartial(plan *streamPlan) {
	if _, err := os.Stat(m.metaPath(plan.key)); err == nil {
		return // 已有位图，走正常补块
	}
	st, err := os.Stat(m.path(plan.key))
	if err != nil || st.Size() <= 0 || st.Size() >= plan.total {
		return
	}
	n := int(st.Size() / streamBlockSize) // 只认写满的整块，半块当没有
	if n <= 0 {
		return
	}
	sm := &streamMeta{Size: plan.total, Blocks: bytes.Repeat([]byte{'0'}, numBlocks(plan.total))}
	moovB0, moovB1 := int64(-1), int64(-2)
	if plan.moov != nil && plan.moovEnd > plan.moovStart {
		moovB0, moovB1 = plan.moovStart/streamBlockSize, (plan.moovEnd-1)/streamBlockSize
	}
	for i := 0; i < n; i++ {
		b := int64(i)
		if b >= moovB0 && b <= moovB1 {
			continue
		}
		sm.set(b)
	}
	m.saveMeta(plan.key, sm)
}

// streamLock 返回每个缓存键一把互斥锁（串行化同一分集的补块与读写）。
func (m *Manager) streamLock(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slocks == nil {
		m.slocks = map[string]*sync.Mutex{}
	}
	if lk, ok := m.slocks[key]; ok {
		return lk
	}
	lk := &sync.Mutex{}
	m.slocks[key] = lk
	return lk
}

func (m *Manager) metaPath(key string) string { return m.path(key) + ".meta" }

func (m *Manager) loadMeta(key string, total int64) *streamMeta {
	if data, err := os.ReadFile(m.metaPath(key)); err == nil {
		var sm streamMeta
		if json.Unmarshal(data, &sm) == nil && sm.Size == total && int64(len(sm.Blocks)) == int64(numBlocks(total)) {
			return &sm
		}
	}
	return &streamMeta{Size: total, Blocks: bytes.Repeat([]byte{'0'}, numBlocks(total))}
}

func (m *Manager) saveMeta(key string, sm *streamMeta) {
	data, _ := json.Marshal(sm)
	tmp := m.metaPath(key) + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		os.Rename(tmp, m.metaPath(key))
	}
}

// validMP4Box 粗看文件头是不是一个像样的 MP4。
// 正常文件头是大小 + 盒子类型（ftyp/moov/styp/moof…）；半截文件、被清零的文件
// 开头是一串 0，这种绝不能当成「旧版整文件缓存」直接拿去播。
func validMP4Box(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var h [12]byte
	if _, err := io.ReadFull(f, h[:]); err != nil {
		return false
	}
	box := string(h[4:8])
	switch box {
	case "ftyp", "styp", "moov", "moof", "free", "skip", "wide", "mdat", "uuid", "sidx":
		return h[0] != 0 || h[1] != 0 || h[2] != 0 || h[3] != 0
	}
	return false
}

// mp4Truncated 顺着顶层盒子走一遍，看有没有盒子被文件尾截断。
// 半截下载的文件头往往完全正常（ftyp/moov 都在），区别只在最后一个 mdat
// 声明的大小比实际文件大——实测第 1 集 1080p 只落了 16MB，mdat 却写着 29MB。
// 这种文件要是被当成完整缓存直接喂给浏览器，播放器会在数据耗尽的地方
// 触发 ended，表现就是「一集播到一半自己跳到下一集」。
func mp4Truncated(p string) (truncated, bad bool) {
	f, err := os.Open(p)
	if err != nil {
		return true, true
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return true, true
	}
	size := st.Size()
	var h [16]byte
	off := int64(0)
	for off+8 <= size {
		if _, err := f.ReadAt(h[:8], off); err != nil {
			return false, true
		}
		boxSize := int64(binary.BigEndian.Uint32(h[:4]))
		hdr := int64(8)
		if boxSize == 1 {
			if _, err := f.ReadAt(h[8:16], off+8); err != nil {
				return false, true
			}
			boxSize = int64(binary.BigEndian.Uint64(h[8:16]))
			hdr = 16
		}
		if boxSize == 0 {
			// size 写成 0 表示「一直到文件尾」，正常只出现在最后一个盒子
			return false, false
		}
		if boxSize < hdr {
			return false, true
		}
		end := off + boxSize
		if end > size {
			return true, false
		}
		off = end
	}
	// 正好停在文件尾才算完整；尾部还剩几个字节说明盒子结构断了
	return false, off != size
}

// cacheComplete 判断磁盘缓存是否完整可直接当明文文件用。
// 没有 meta 的旧版整文件缓存视为完整；meta 损坏或与文件不符视为不完整。
// 一旦确认为完整就记进 m.done，后续请求直接返回，不再碰磁盘元数据。
func (m *Manager) cacheComplete(key string) bool {
	p := m.path(key)
	st, err := os.Stat(p)
	if err != nil || st.Size() == 0 {
		// 内存里还记着「这集完整」，盘上却没了（用户清了缓存、被 trim 删掉、
		// 或手动删了文件）。脏标记会让 Cached 返回一个打不开的路径，播放器
		// 拿到 404 后报「格式错误」，所以这里必须把标记一起作废。
		// 只删 done、不删 plans：计划里的 moov 还能用，重新取流不必再解析一次。
		m.mu.Lock()
		delete(m.done, key)
		m.mu.Unlock()
		return false
	}
	if m.isDone(key) {
		return true
	}
	data, err := os.ReadFile(m.metaPath(key))
	if err != nil {
		// 没有位图：可能是旧版整文件缓存，也可能是上次中途退出/切集留下的半截文件。
		// 只验文件头不够——半截文件的 ftyp/moov 都是好的，要顺着盒子走一遍看
		// 最后一个 mdat 有没有被截断，否则就会「播到一半自己结束」。
		if !validMP4Box(p) {
			os.Remove(p)
			return false
		}
		if trunc, bad := mp4Truncated(p); trunc || bad {
			// 文件留着：serveStream 会给它重建位图，把已经下好的部分接着用。
			return false
		}
		m.markDone(key) // 旧版整文件缓存
		return true
	}
	var sm streamMeta
	if json.Unmarshal(data, &sm) != nil {
		return false
	}
	if sm.Size != st.Size() || int64(len(sm.Blocks)) != int64(numBlocks(st.Size())) {
		return false
	}
	if bytes.IndexByte(sm.Blocks, '0') < 0 {
		m.markDone(key)
		return true
	}
	return false
}

// markDone / isDone / forgetDone 维护「这一集已经整份落盘」的内存标记。
func (m *Manager) markDone(key string) {
	m.mu.Lock()
	if m.done == nil {
		m.done = map[string]bool{}
	}
	m.done[key] = true
	m.mu.Unlock()
}

func (m *Manager) isDone(key string) bool {
	m.mu.Lock()
	ok := m.done[key]
	m.mu.Unlock()
	return ok
}

func (m *Manager) forgetDone(key string) {
	m.mu.Lock()
	delete(m.done, key)
	delete(m.plans, key)
	m.mu.Unlock()
}

func blockBounds(b, total int64) (int64, int64) {
	s := b * streamBlockSize
	e := s + streamBlockSize - 1
	if e > total-1 {
		e = total - 1
	}
	return s, e
}

// serveStream 处理一个媒体请求：按需补块，然后从磁盘缓存读出响应。
func (m *Manager) serveStream(w http.ResponseWriter, r *http.Request, plan *streamPlan) {
	total := plan.total
	start, end, status := parseRange(r.Header.Get("Range"), total)
	if start < 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if status == http.StatusPartialContent {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}

	f, err := openCache(m.path(plan.key))
	if err != nil {
		http.Error(w, "缓存文件打开失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()

	// 有半截旧文件（下载到一半被切集/断网打断）就先接管：按已落盘的整块
	// 重建位图，后面只补缺的部分。放在 fillSpan 之前，否则会被当成空文件重下。
	m.adoptPartial(plan)

	// 边下边送：Chromium 播放时发的就是 Range: bytes=0-（整集），如果先把
	// 整个范围补齐再返回，用户就得盯着「正在取片…」等整集下完（24MB 弱网
	// 十几秒，看起来就像卡死）。所以先补开头一小段，立刻写响应头并 flush，
	// 之后每补齐一段就往前推一次。
	pos := start
	first := alignBlockEnd(min64(end, pos+streamFirstSpan-1), total, end)
	if err := m.fillSpan(r.Context(), plan, f, pos, first); err != nil {
		w.Header().Del("Content-Length")
		w.Header().Del("Content-Range")
		http.Error(w, "取流失败: "+err.Error(), http.StatusBadGateway)
		return
	}

	w.WriteHeader(status)
	flusher, _ := w.(http.Flusher)
	bufp := streamBufPool.Get().(*[]byte)
	defer streamBufPool.Put(bufp)
	buf := *bufp

	for pos <= end {
		// 只送「已经从磁盘齐了」的连续区间，没齐的部分不能凭空写出去。
		hi := m.coveredUpTo(plan.key, total, pos, end)
		if hi < pos {
			// 补过一轮还是没有可送的数据（块没标记成功）。这时候继续循环
			// 就是原地打转，直接断开让浏览器自己重发 Range。
			return
		}
		for p := pos; p <= hi; {
			n := int64(len(buf))
			if hi-p+1 < n {
				n = hi - p + 1
			}
			if _, err := f.ReadAt(buf[:n], p); err != nil && err != io.EOF {
				return
			}
			if nw, err := w.Write(buf[:n]); err != nil || int64(nw) != n {
				return
			}
			p += n
		}
		if flusher != nil {
			flusher.Flush()
		}
		pos = hi + 1
		if pos > end {
			return
		}
		// 下一段：一次多补一点，减少 CDN 往返；补完再回到上面继续送。
		next := alignBlockEnd(min64(end, pos+streamNextSpan-1), total, end)
		if err := m.fillSpan(r.Context(), plan, f, pos, next); err != nil {
			return // 响应头已经发出去了，只能断开让浏览器自己重试
		}
	}
}

// fillSpan 补齐 [s,e] 范围内的缺块。补块必须串行：同一集同时来几个 Range
// 请求时，避免重复下载同一块、也避免两份 meta 互相覆盖。但写响应绝不能
// 占着这把锁——弱网或用户拖走进度条后旧连接还在慢慢读，会把后面所有请求
// 堵死。磁盘写入用 pwrite、读取用 pread，同一个文件句柄并发是安全的。
//
// 两点保证拖动进度条的响应速度：
//   - 新补块顶掉旧补块：浏览器拖动后旧连接已经没人要了，只要它正在补的
//     区间和新位置不重叠就取消它，锁立即让给新位置；排队期间被顶掉的
//     请求在拿到锁后直接返回，不再白拉。
//   - 单轮补块有总时限：CDN 半路卡住时到点就退，不会永远占着锁。
func (m *Manager) fillSpan(parent context.Context, plan *streamPlan, f *os.File, s, e int64) error {
	ctx, cancel := context.WithTimeout(parent, streamFillTimeout)
	defer cancel()
	gen := plan.beginFill(cancel, s, e)
	defer plan.endFill(gen)

	lock := m.streamLock(plan.key)
	lock.Lock()
	defer lock.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	meta := m.loadMeta(plan.key, plan.total)
	return m.fillRange(ctx, plan, meta, f, s, e)
}

// coveredUpTo 返回从 pos 开始连续已落盘到磁盘的最后一个字节（不超过 end）。
// 只看块位图，不碰网络。
func (m *Manager) coveredUpTo(key string, total, pos, end int64) int64 {
	meta := m.loadMeta(key, total)
	hi := pos - 1
	for b := pos / streamBlockSize; ; b++ {
		bs, be := blockBounds(b, total)
		if bs > end {
			break
		}
		if !meta.covered(b) || bs > hi+1 {
			break
		}
		if be > end {
			be = end
		}
		hi = be
	}
	return hi
}

// alignBlockEnd 把区间右端向上对齐到块尾：块是缓存完整性的最小单位，
// 只补半块的话下次还得重下这一块。
func alignBlockEnd(e, total, limit int64) int64 {
	x := (e/streamBlockSize+1)*streamBlockSize - 1
	if x > total-1 {
		x = total - 1
	}
	if x > limit {
		x = limit
	}
	return x
}

// streamBufPool 复用 256KB 的转发缓冲。播放一集会发几十个 Range 请求，
// 每次都新分配一块大内存只会给 GC 添活。
var streamBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 256<<10)
		return &b
	},
}

// openCache 打开（必要时创建）分集缓存文件。
// Windows 上文件刚创建的那一下，杀软/索引服务会短暂持有句柄，并发打开
// 可能拿到 sharing violation；重试几次比让用户看到 500 划算得多。
func openCache(p string) (*os.File, error) {
	var err error
	for i := 0; i < 4; i++ {
		var f *os.File
		if f, err = os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o644); err == nil {
			return f, nil
		}
		time.Sleep(time.Duration(20*(i+1)) * time.Millisecond)
	}
	return nil, err
}

// parseRange 解析 Range 头，返回 (start, end, status)。
// 无 Range 返回整文件（200）；无法满足时 start=-1。
func parseRange(h string, total int64) (int64, int64, int) {
	full := func() (int64, int64, int) { return 0, total - 1, http.StatusOK }
	if h == "" {
		return full()
	}
	trimmed := strings.TrimSpace(h)
	if !strings.HasPrefix(trimmed, "bytes=") {
		return full()
	}
	spec := strings.TrimSpace(trimmed[len("bytes="):])
	if spec == "" || strings.Contains(spec, ",") {
		return full() // 多段 Range 不支持，退回整文件
	}
	dash := strings.Index(spec, "-")
	if dash < 0 {
		return full()
	}
	a, b := strings.TrimSpace(spec[:dash]), strings.TrimSpace(spec[dash+1:])
	if a == "" { // bytes=-N：末尾 N 字节
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			return full()
		}
		start := total - n
		if start < 0 {
			start = 0
		}
		return start, total - 1, http.StatusPartialContent
	}
	start, err := strconv.ParseInt(a, 10, 64)
	if err != nil || start < 0 || start >= total {
		return -1, 0, 0
	}
	end := total - 1
	if b != "" {
		if e2, err := strconv.ParseInt(b, 10, 64); err == nil && e2 < end {
			end = e2
		}
		if end < start {
			return -1, 0, 0
		}
	}
	return start, end, http.StatusPartialContent
}

// byteTask 是一段需要从 CDN 取回（透传+解密）后写入缓存的字节区间。
type byteTask struct{ s, e int64 }

// fillRange 把 [start,end] 覆盖到的缓存块补齐。
// 块的完成度用 pending 计数追踪：块内每个字节都写过了才标记 covered，
// 避免"横跨 moov 边界的块只写了一半就被当成完整"。
func (m *Manager) fillRange(ctx context.Context, plan *streamPlan, meta *streamMeta, f *os.File, start, end int64) error {
	changed := false
	// 位图必须在退出时落盘，包括提前 return 的错误路径：切集、拖进度条、
	// 断网都会让 context 取消，已经写进文件的块如果不记下来，就会留下
	// 「16MB 数据 + 没有 .meta」的文件，下次被当成完整缓存直接播——正是
	// 这次「第 1 集播一半跳下一集」的成因。
	defer func() {
		if !changed {
			return
		}
		m.saveMeta(plan.key, meta)
		// 块全齐了：记住这一集已经完整，之后 Cached 不再读盘。
		if bytes.IndexByte(meta.Blocks, '0') < 0 {
			m.markDone(plan.key)
		}
	}()
	pending := map[int64]int64{} // block -> 剩余未写字节数
	dec := func(s, e int64) {    // 记录 [s,e] 已写入
		for b := s / streamBlockSize; b <= e/streamBlockSize; b++ {
			if _, ok := pending[b]; !ok {
				continue
			}
			bs, be := blockBounds(b, meta.Size)
			lo, hi := max64(bs, s), min64(be, e)
			if lo > hi {
				continue
			}
			pending[b] -= hi - lo + 1
			if pending[b] <= 0 {
				delete(pending, b)
				meta.set(b)
				changed = true
			}
		}
	}

	var tasks []byteTask
	b0, b1 := start/streamBlockSize, end/streamBlockSize
	for b := b0; b <= b1; b++ {
		if meta.covered(b) {
			continue
		}
		bs, be := blockBounds(b, meta.Size)
		pending[b] = be - bs + 1
		if plan.moov != nil && be >= plan.moovStart && bs <= plan.moovEnd-1 {
			// 与 moov 交叠的块：moov 部分直接写改写后的字节，其余走网络
			s0 := max64(bs, plan.moovStart)
			e0 := min64(be, plan.moovEnd-1)
			if _, err := f.WriteAt(plan.moov[s0-plan.moovStart:e0-plan.moovStart+1], s0); err != nil {
				return err
			}
			dec(s0, e0)
			if bs < plan.moovStart {
				tasks = append(tasks, byteTask{bs, plan.moovStart - 1})
			}
			if be > plan.moovEnd-1 {
				tasks = append(tasks, byteTask{plan.moovEnd, be})
			}
		} else {
			tasks = append(tasks, byteTask{bs, be})
		}
	}

	// 相邻任务合并成大窗口抓取，但只写回各自的子区间——
	// 任务之间的空隙（moov、已覆盖块）绝不能用原始字节覆盖。
	for _, g := range mergeTasks(tasks) {
		buf, ws, err := m.fetchDecryptWindow(ctx, plan, g.fetch.s, g.fetch.e)
		if err != nil {
			return err
		}
		for _, t := range g.parts {
			if _, err := f.WriteAt(buf[t.s-ws:t.e-ws+1], t.s); err != nil {
				return err
			}
			dec(t.s, t.e)
		}
	}
	return nil
}

// taskGroup 是一次 CDN 抓取（fetch）与其真正要写回的子区间（parts）。
type taskGroup struct {
	fetch byteTask
	parts []byteTask
}

// mergeTasks 把相邻任务合并成更大的抓取窗口（间隔 ≤1MB、总量 ≤8MB）。
// 合并只影响抓取范围；parts 保留原始子区间，写入时逐一写回。
func mergeTasks(ts []byteTask) []taskGroup {
	if len(ts) == 0 {
		return nil
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].s < ts[j].s })
	var out []taskGroup
	cur := taskGroup{fetch: ts[0], parts: []byteTask{ts[0]}}
	for _, t := range ts[1:] {
		gap := t.s - cur.fetch.e - 1
		if gap >= 0 && gap <= streamMaxGap && t.e-cur.fetch.s+1 <= streamMaxWindow {
			cur.fetch.e = t.e
			cur.parts = append(cur.parts, t)
		} else {
			out = append(out, cur)
			cur = taskGroup{fetch: t, parts: []byteTask{t}}
		}
	}
	return append(out, cur)
}

// fetchDecryptWindow 拉取覆盖 [s,e] 的窗口（向两侧扩展到完整样本边界），
// 在窗口内逐样本 CTR 解密，返回 (窗口字节, 窗口起点)。
func (m *Manager) fetchDecryptWindow(ctx context.Context, plan *streamPlan, s, e int64) ([]byte, int64, error) {
	ws, we := s, e
	if len(plan.samples) > 0 {
		for {
			lo := sort.Search(len(plan.samples), func(i int) bool {
				return plan.samples[i].Off+plan.samples[i].Size > ws
			})
			hi := sort.Search(len(plan.samples), func(i int) bool {
				return plan.samples[i].Off > we
			}) - 1
			if lo >= len(plan.samples) || hi < 0 || lo > hi {
				break
			}
			nws, nwe := ws, we
			if plan.samples[lo].Off < nws {
				nws = plan.samples[lo].Off
			}
			if end := plan.samples[hi].Off + plan.samples[hi].Size - 1; end > nwe {
				nwe = end
			}
			if nws == ws && nwe == we {
				break
			}
			ws, we = nws, nwe
		}
	}

	buf, err := m.fetchWindow(ctx, plan, ws, we)
	if err != nil {
		return nil, 0, err
	}
	if int64(len(buf)) != we-ws+1 {
		return nil, 0, fmt.Errorf("窗口长度不符 %d/%d", len(buf), we-ws+1)
	}

	if plan.contentKey != nil && len(plan.samples) > 0 {
		block, kerr := aes.NewCipher(plan.contentKey)
		if kerr != nil {
			return nil, 0, kerr
		}
		lo := sort.Search(len(plan.samples), func(i int) bool {
			return plan.samples[i].Off+plan.samples[i].Size > ws
		})
		for i := lo; i < len(plan.samples) && plan.samples[i].Off <= we; i++ {
			sm := plan.samples[i]
			idx := sm.Off - ws
			if idx < 0 || idx+sm.Size > int64(len(buf)) {
				continue // 扩展逻辑保证不会发生
			}
			ctr := make([]byte, 16)
			copy(ctr, sm.IV)
			stream := cipher.NewCTR(block, ctr)
			stream.XORKeyStream(buf[idx:idx+sm.Size], buf[idx:idx+sm.Size])
		}
	}
	return buf, ws, nil
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// FetchAll 把流式代理的虚拟文件完整取回内存（测试/校验用）。
func (m *Manager) FetchAll(ctx context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	plan := m.plans[key]
	m.mu.Unlock()
	if plan == nil {
		return nil, errors.New("没有该 key 的流式计划")
	}
	lock := m.streamLock(plan.key)
	lock.Lock()
	defer lock.Unlock()

	meta := m.loadMeta(plan.key, plan.total)
	f, err := os.OpenFile(m.path(plan.key), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := m.fillRange(ctx, plan, meta, f, 0, plan.total-1); err != nil {
		return nil, err
	}
	out := make([]byte, plan.total)
	if _, err := io.ReadFull(f, out); err != nil {
		return nil, err
	}
	return out, nil
}

// PickStream 供测试复用与 Prepare 同一条选流规则。
func PickStream(streams []model.Stream, quality string) (model.Stream, bool) {
	return pickStream(streams, quality)
}
