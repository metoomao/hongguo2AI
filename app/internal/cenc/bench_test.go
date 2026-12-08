package cenc

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"testing"
)

// 模拟红果真实分集的样本规模：约 40MB 文件、每条视频样本 ~8KB、约 5000 条样本。
func benchData(b *testing.B, sampleSize, samples int) ([]byte, []byte) {
	key := make([]byte, 16)
	rand.Read(key)
	total := sampleSize * samples
	data := make([]byte, total)
	rand.Read(data)
	ivs := make([][]byte, samples)
	for i := range ivs {
		ivs[i] = make([]byte, 8)
		rand.Read(ivs[i])
	}
	return data, nil // key/ivs 经闭包使用
}

// 当前实现的模式：每条样本单独 NewCTR
func BenchmarkPerSampleCTR(b *testing.B) {
	key := make([]byte, 16)
	rand.Read(key)
	block, _ := aes.NewCipher(key)
	sampleSize, samples := 8192, 5000 // ~40MB
	ivs := make([][]byte, samples)
	for i := range ivs {
		ivs[i] = make([]byte, 16)
		rand.Read(ivs[i])
	}
	buf := make([]byte, sampleSize)
	b.SetBytes(int64(sampleSize))
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		for i := 0; i < samples; i++ {
			ctr := make([]byte, 16)
			copy(ctr, ivs[i])
			stream := cipher.NewCTR(block, ctr)
			stream.XORKeyStream(buf, buf)
		}
	}
}

// 对照组：同一密钥下整块连续 CTR（不考虑每样本 IV 的语义，仅测吞吐上限）
func BenchmarkWholeCTR(b *testing.B) {
	key := make([]byte, 16)
	rand.Read(key)
	block, _ := aes.NewCipher(key)
	iv := make([]byte, 16)
	rand.Read(iv)
	buf := make([]byte, 8192*5000) // ~40MB
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		stream := cipher.NewCTR(block, iv)
		stream.XORKeyStream(buf, buf)
	}
}
