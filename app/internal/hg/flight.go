package hg

import "sync"

// flight 按键合并并发请求：同一时刻同一个 key 只跑一次 fn，其余调用者
// 等结果直接复用。等价于 golang.org/x/sync/singleflight，用泛型省掉类型断言。
//
// 用在「同一个东西被同时要很多次」的地方：进播放页时解析地址、拉剧评、
// 拉弹幕是三个并发请求，前端切标签、连点重试也会重复要同一份数据。
type flight[T any] struct {
	mu sync.Mutex
	m  map[string]*flightCall[T]
}

type flightCall[T any] struct {
	wg  sync.WaitGroup
	val T
	err error
}

func (f *flight[T]) Do(key string, fn func() (T, error)) (T, error) {
	f.mu.Lock()
	if f.m == nil {
		f.m = map[string]*flightCall[T]{}
	}
	if c, ok := f.m[key]; ok {
		f.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &flightCall[T]{}
	c.wg.Add(1)
	f.m[key] = c
	f.mu.Unlock()

	func() {
		// 用 defer 收尾：fn 里万一 panic，等待者也不会被永久卡住。
		defer func() {
			f.mu.Lock()
			delete(f.m, key)
			f.mu.Unlock()
			c.wg.Done()
		}()
		c.val, c.err = fn()
	}()
	return c.val, c.err
}
