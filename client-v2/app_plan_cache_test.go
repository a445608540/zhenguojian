package main

// planCache resolve 协调回归测试（连播卡死 fix，2026-11-26）。
//
// 背景（插桩实证）：核心播放槽「后来者杀先到者」（nativeBeginPlayback 按
// sequence cancel 旧 ctx）。EOF 瞬间 PlayerOpen(ep N) 与 PreloadEpisode(ep N+1)
// 1ms 内先后派发 native.Resolve，预热链路后到即秒杀本集解析——卡死在片尾。
// 对策：①预热侧 waitOpenIdle 让路 ②同键 resolveShared 合并。

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zhenguojian/client-v2/internal/player"
)

func TestPlanCacheWaitOpenIdleLetsOpenGoFirst(t *testing.T) {
	c := newPlanCache()
	// 场景：预热派发前 Open 在飞。
	// 预热已经派发后 Open 才到 → Open seq 更大，核心会杀预热（预期内，
	// 我们 v2 层管不了核心内的事）；这里验证的是**预热派发前**会让路。
	release := c.beginOpen() // 模拟一次 Open 侧 resolve 在飞

	// 预热侧：必须在后台等，直到 Open 出闸
	waitDone := make(chan struct{})
	go func() {
		c.waitOpenIdle()
		close(waitDone)
	}()

	select {
	case <-waitDone:
		t.Fatal("Open 在飞时 waitOpenIdle 不应放行")
	case <-time.After(150 * time.Millisecond):
		// 预期：仍在等待
	}

	release() // Open 出闸 → 预热放行
	select {
	case <-waitDone:
	case <-time.After(time.Second):
		t.Fatal("Open 出闸后 waitOpenIdle 应立即放行")
	}
}

func TestPlanCacheResolveSharedDedupsSameKey(t *testing.T) {
	c := newPlanCache()
	want := player.Plan{URL: "http://x/y.mp4"}
	var coreCalls atomic.Int32
	// fetch 慢：模拟 15s+ 指纹链路，两个并发调用只应派发一次核心
	releaseGate := make(chan struct{})
	fetch := func() (player.Plan, error) {
		coreCalls.Add(1)
		<-releaseGate
		return want, nil
	}

	var wg sync.WaitGroup
	results := make([]player.Plan, 2)
	errs := make([]error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); results[0], errs[0] = c.resolveShared(context.Background(), "k", fetch) }()
	time.Sleep(50 * time.Millisecond) // 确保第一个先登记 flight
	go func() { defer wg.Done(); results[1], errs[1] = c.resolveShared(context.Background(), "k", fetch) }()
	time.Sleep(50 * time.Millisecond)

	close(releaseGate)
	wg.Wait()
	if coreCalls.Load() != 1 {
		t.Fatalf("同键并发 resolve 应合并为一次核心调用，实际 %d 次", coreCalls.Load())
	}
	for i := range results {
		if errs[i] != nil || results[i].URL != want.URL {
			t.Fatalf("调用 %d 应拿到共享结果: %+v err=%v", i, results[i], errs[i])
		}
	}
}

func TestPlanCacheResolveSharedErrorSharedAndCleared(t *testing.T) {
	c := newPlanCache()
	boom := errors.New("上游拒绝")
	n := 0
	plan, err := c.resolveShared(context.Background(), "k", func() (player.Plan, error) {
		n++
		return player.Plan{}, boom
	})
	if !errors.Is(err, boom) || plan.URL != "" {
		t.Fatalf("首次应拿到上游错误: %v", err)
	}
	// flight 结束后同键应可重新派发（缓存 miss 不残留旧 flight）
	plan2, err2 := c.resolveShared(context.Background(), "k", func() (player.Plan, error) {
		return player.Plan{URL: "http://ok/2.mp4"}, nil
	})
	if err2 != nil || plan2.URL != "http://ok/2.mp4" {
		t.Fatalf("失败后应可重派发: %v", err2)
	}
	if n != 1 {
		t.Fatalf("fetch 应只执行 1 次, 实际 %d", n)
	}
}

func TestPlanCacheResolveSharedFetchPanicNoDeadlock(t *testing.T) {
	c := newPlanCache()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.resolveShared(context.Background(), "k", func() (player.Plan, error) {
			panic("核心炸了")
		})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fetch panic 后应返回错误而不是卡死 flight")
	}
	// panic 后 flight 必须被清掉：同键可重试
	plan, err := c.resolveShared(context.Background(), "k", func() (player.Plan, error) {
		return player.Plan{URL: "http://ok/3.mp4"}, nil
	})
	if err != nil || plan.URL != "http://ok/3.mp4" {
		t.Fatalf("panic 清理后重试应成功: %v", err)
	}
}

func TestPlanCacheWarmFromMapsRespectsOpenPriority(t *testing.T) {
	// warmFromMaps 全链路：Open 在飞 → 预热等待 → Open 出闸后预热放行并写缓存。
	oldFetch := resolvePlanFromCore
	t.Cleanup(func() { resolvePlanFromCore = oldFetch })
	resolvePlanFromCore = func(drama, chapter map[string]any, index, quality int) (player.Plan, error) {
		return player.Plan{URL: "http://warm/7.mp4"}, nil
	}

	c := newPlanCache()
	release := c.beginOpen()

	warmDone := make(chan struct{})
	go func() {
		defer close(warmDone)
		if _, err := c.warmFromMaps(
			map[string]any{"id": "drama-1"},
			map[string]any{"id": "ch-7"},
			7, 0, "drama-1"); err != nil {
			t.Errorf("warmFromMaps 失败: %v", err)
		}
	}()
	// 不放行：预热不能提前开始 fetch（等 150ms 无副作用）
	select {
	case <-warmDone:
		t.Fatal("Open 在飞时 warmFromMaps 不应完成")
	case <-time.After(150 * time.Millisecond):
	}
	release()
	<-warmDone
	// 预热结果已入缓存
	if plan, ok := c.get(planKey("drama-1", map[string]any{"id": "ch-7"}, 7, 0)); !ok || plan.URL != "http://warm/7.mp4" {
		t.Fatal("预热结果应入缓存")
	}
}
