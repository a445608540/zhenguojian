package player_test

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// SetProperty 让 fakeMpv 满足 Service.SetWid 的窄接口断言（真实 *mpv.Player
// 同样满足）。记录实时下发的 wid 属性，供回归断言。
func (f *fakeMpv) SetProperty(name string, value any) error {
	f.record("setprop:" + name + "=" + strconv.Itoa(value.(int)))
	return nil
}

// TestSetWidLiveApplyToRunningPlayer（fix.11）：mpv 已在跑（先于 attach spawn，
// 独立窗语义），此后 SetWid(hwnd) 必须对存活实例实时下发 wid 属性——
// 2.1.2 安装版实锤：loadfile 复用永不 respawn，只改 cfg 的话这一集永远
// 进不了视频面（内嵌黑屏、独立窗兜底）。
func TestSetWidLiveApplyToRunningPlayer(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.svc.Open(context.Background(), openReq(1)); err != nil {
		t.Fatalf("Open: %v", err)
	}
	f := h.l.nth(0)

	h.svc.SetWid(0x1234) // attach 晚到：实例存活、wid 变化 → 应实时下发

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.hasCall("setprop:wid=4660") { // 0x1234 = 4660
			if got := h.svc.EmbedWid(); got != 0x1234 {
				t.Fatalf("cfg wid 未记录: %d", got)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("存活实例未收到实时 wid 下发；calls=%v", f.calls)
}

// TestSetWidSkipWhenSameOrDead：wid 不变或实例已死时不应下发（幂等/防抖）。
func TestSetWidSkipWhenSameOrDead(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.svc.Open(context.Background(), openReq(1)); err != nil {
		t.Fatalf("Open: %v", err)
	}
	f := h.l.nth(0)

	h.svc.SetWid(0x1234)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !f.hasCall("setprop:wid=4660") {
		time.Sleep(10 * time.Millisecond)
	}
	if !f.hasCall("setprop:wid=4660") {
		t.Fatalf("首次 SetWid 应实时下发；calls=%v", f.calls)
	}
	n := f.callIndex("setprop:wid=4660")

	h.svc.SetWid(0x1234) // 相同 wid → 不重复下发
	time.Sleep(100 * time.Millisecond)
	if f.callIndex("setprop:wid=4660") != n {
		t.Fatal("wid 未变化时不应重复实时下发")
	}

	_ = f.Quit(context.Background()) // 实例死亡
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && f.Alive() {
		time.Sleep(10 * time.Millisecond)
	}
	h.svc.SetWid(0x5678) // 实例已死 → 不下发（等下次 spawn 带上 --wid）
	time.Sleep(100 * time.Millisecond)
	if f.hasCall("setprop:wid=22136") {
		t.Fatal("实例已死时不应实时下发")
	}
	if got := h.svc.EmbedWid(); got != 0x5678 {
		t.Fatalf("cfg wid 应仍被更新: %d", got)
	}
}
