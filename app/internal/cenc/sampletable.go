package cenc

import "sort"

// Sample 是一条加密样本在文件中的定位（供流式解密代理使用）。
type Sample struct {
	Off  int64  // 文件偏移
	Size int64  // 字节数
	IV   []byte // 每样本 IV（8 或 16 字节，CTR 时右侧补零到 16）
}

// Analyze 从 moov 原始字节中提取所有加密样本，按文件偏移升序返回。
//
// moov 参数是恰好一个 moov box 的完整字节（从 box 头开始），
// 流式代理先通过 HTTP Range 从 CDN 取回 moov，再调本函数建样本表。
func Analyze(moov []byte) ([]Sample, error) {
	traks, err := parseMovie(moov)
	if err != nil {
		return nil, err
	}
	var out []Sample
	for _, t := range traks {
		for i := range t.sizes {
			if i >= len(t.ivs) || t.sizes[i] <= 0 || t.offsets[i] < 0 {
				continue
			}
			iv := t.ivs[i]
			if len(iv) == 0 {
				continue
			}
			out = append(out, Sample{Off: t.offsets[i], Size: t.sizes[i], IV: iv})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Off < out[j].Off })
	return out, nil
}
