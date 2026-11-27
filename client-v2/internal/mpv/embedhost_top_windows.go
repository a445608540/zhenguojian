//go:build windows

package mpv

// embedhost_top_windows.go：顶层自有（owned）视频面窗 —— Electron 壳专用。
//
// 为什么不用「Electron BaseWindow 子窗」（videoSurface.js）也不用旧的
// 「WS_CHILD 塞进宿主窗」（NewEmbedHost，Wails 时代遗物）：实机（Windows
// 4K/150% 缩放）对照实验证明 Electron 的 DirectComposition 窗口树无法合成
// 外部进程的 D3D 子窗内容——mpv 渲染窗存在、IsWindowVisible=1、矩形正确，
// 屏幕却全黑；同一 mpv --wid 嵌入普通 Win32 窗口（记事本对照组）画面正常。
// 故视频面由 sidecar 直接建**普通 Win32 顶层窗**：
//   - GWL_HWNDPARENT 挂 owner=Electron 主窗 → 永远压在主窗之上、随主窗消亡；
//   - WS_EX_TRANSPARENT 整窗命中穿透 → 鼠标全落回主窗 DOM（控制条/弹幕层交互不抢）；
//   - WS_EX_TOOLWINDOW|WS_EX_NOACTIVATE → 不进任务栏/Alt-Tab、不抢焦点；
//   - 几何以**物理像素**屏幕坐标投喂（Electron main 换算好），MoveWindow 直摆。
// 这与 v1 Wails 的「mpv 子窗 + HTML 控制层」同构，属于验证过的老路。

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"zhenguojian/client-v2/internal/winapi"

	"golang.org/x/sys/windows"
)

const (
	// 顶层视频面样式
	wsPopupEmbed       = 0x80000000 // WS_POPUP：无边框顶层窗
	wsClipsiblings     = 0x04000000
	wsClipchildren     = 0x02000000
	wsExToolwindowTop  = 0x00000080
	wsExTransparentTop = 0x00000020
	wsExNoactivateTop  = 0x08000000
)

// GWLP_HWNDPARENT = -8：直接写常量，别玩位运算花活。
const gwlpHwndParent = ^uintptr(7) // 0xFFFF...F8 = -8 的 uintptr 形状

// 顶层窗专用的额外 user32 导出（init 追加进共享 procEmbed 表）。
func init() {
	for _, n := range []string{"GetMessageW", "TranslateMessage", "DispatchMessageW", "SetWindowLongPtrW", "PostMessageW"} {
		procEmbed[n] = user32Embed.NewProc(n)
	}
}

// msgW：MSG 结构（x/sys 未导出），按 64 位布局手写。
type msgW struct {
	hwnd     windows.HWND
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       struct{ X, Y int32 }
	lPrivate uint32
}

var (
	topMu     sync.Mutex
	topHwnd   windows.HWND
	topOwner  windows.HWND
	topReady  chan struct{} // 首次创建完成（含失败）
	topErr    error
	topOnce   bool
	topClosed bool
)

// EnsureEmbedSurfaceTop 创建（或复用）顶层视频面窗并挂 owner，返回 hwnd。
// 幂等：已有窗直接返回；owner 变了（理论上只有壳重启才会）重挂。
// 窗口归创建线程私有（Win32 窗口线程亲和），首个调用者起的 goroutine
// 锁线程建窗 + 永久跑消息泵。
func EnsureEmbedSurfaceTop(owner uintptr) (uintptr, error) {
	topMu.Lock()
	if topClosed {
		topMu.Unlock()
		return 0, fmt.Errorf("mpv: 顶层视频面窗已销毁")
	}
	if topHwnd != 0 {
		if topOwner != windows.HWND(owner) {
			procEmbed["SetWindowLongPtrW"].Call(uintptr(topHwnd), gwlpHwndParent, owner)
			topOwner = windows.HWND(owner)
		}
		h := uintptr(topHwnd)
		topMu.Unlock()
		return h, nil
	}
	if !topOnce {
		topOnce = true
		topReady = make(chan struct{})
		ownerHwnd := windows.HWND(owner)
		go embedSurfaceThread(ownerHwnd)
	}
	ready := topReady
	topMu.Unlock()
	<-ready
	topMu.Lock()
	defer topMu.Unlock()
	if topErr != nil {
		return 0, topErr
	}
	if topHwnd != 0 && topOwner != windows.HWND(owner) {
		procEmbed["SetWindowLongPtrW"].Call(uintptr(topHwnd), gwlpHwndParent, owner)
		topOwner = windows.HWND(owner)
	}
	return uintptr(topHwnd), nil
}

// embedSurfaceThread：锁线程 → 建窗 → 永久消息泵（跨线程 SetWindowPos 会
// 同步发消息到本线程，泵停了窗口就僵）。
func embedSurfaceThread(owner windows.HWND) {
	runtime.LockOSThread()
	// ready 信号在「建窗成功/失败」时即发（不是线程退出时）——
	// 否则 EnsureEmbedSurfaceTop 会等到泵退出才醒来（永久死等）。
	defer func() {
		topMu.Lock()
		err := topErr
		hwnd := topHwnd
		topMu.Unlock()
		_ = err
		_ = hwnd
	}()

	if missing := embedAPIMissing(); missing != "" {
		topMu.Lock()
		topErr = fmt.Errorf("mpv: Win32 导出 %s 缺失，内嵌不可用", missing)
		errCopy := topErr
		topMu.Unlock()
		close(topReady)
		_ = errCopy
		return
	}
	if err := registerEmbedClass(); err != nil {
		topMu.Lock()
		topErr = err
		topMu.Unlock()
		close(topReady)
		return
	}
	cls, err := windows.UTF16PtrFromString(EmbedWindowClass)
	if err != nil {
		topMu.Lock()
		topErr = err
		topMu.Unlock()
		close(topReady)
		return
	}
	hostModule, errInst := winapi.SelfModule()
	if errInst != nil {
		topMu.Lock()
		topErr = fmt.Errorf("mpv: 顶层视频面窗取模块句柄失败: %w", errInst)
		topMu.Unlock()
		close(topReady)
		return
	}
	// 先建隐藏态：首帧就绪前不放画面（首显由 ApplyBounds 的 Show 语义决定）。
	ret, callErr, _ := procEmbed["CreateWindowExW"].Call(
		uintptr(wsExToolwindowTop|wsExTransparentTop|wsExNoactivateTop),
		uintptr(unsafe.Pointer(cls)),
		0,
		uintptr(wsPopupEmbed|wsClipsiblings|wsClipchildren),
		0, 0, 1, 1,
		0, // 不带 parent 创建（owner 关系建后用 GWL_HWNDPARENT 挂，才能拿到「owned 顶层窗」）
		0, uintptr(hostModule), 0,
	)
	if ret == 0 {
		topMu.Lock()
		topErr = fmt.Errorf("mpv: CreateWindowExW(%s/top) 失败 (lasterr=%d)", EmbedWindowClass, callErr)
		topMu.Unlock()
		close(topReady)
		return
	}
	topMu.Lock()
	topHwnd = windows.HWND(ret)
	topOwner = owner
	topMu.Unlock()
	// 挂 owner：owned 顶层窗永远压在 owner 之上、随 owner 消亡。
	procEmbed["SetWindowLongPtrW"].Call(ret, gwlpHwndParent, uintptr(owner))
	close(topReady)

	// 消息泵：GetMessage 返回 ≤0（WM_QUIT/错误）才退——窗口存活期与进程等长。
	var m msgW
	for {
		gm, _, _ := procEmbed["GetMessageW"].Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if gm == 0 || gm == ^uintptr(0) {
			return
		}
		procEmbed["TranslateMessage"].Call(uintptr(unsafe.Pointer(&m)))
		procEmbed["DispatchMessageW"].Call(uintptr(unsafe.Pointer(&m)))
	}
}

// EmbedSurfaceBounds 摆位（物理像素屏幕坐标）+ 显隐。与 EmbedHost.ApplyBounds
// 同一套 PlaceDecision 语义：几何照摆、可见性独立（隐藏态也保持真实尺寸，
// mpv drawable 从起手就是对的）。
func EmbedSurfaceBounds(x, y, w, h int, show bool) error {
	topMu.Lock()
	defer topMu.Unlock()
	if topHwnd == 0 {
		return fmt.Errorf("mpv: 顶层视频面窗未创建")
	}
	r, visible := PlaceDecision(Bounds{X: x, Y: y, W: w, H: h, Show: show})
	if r.W < 1 || r.H < 1 {
		procEmbed["ShowWindow"].Call(uintptr(topHwnd), swHide)
		return nil
	}
	procEmbed["MoveWindow"].Call(uintptr(topHwnd), uintptr(r.X), uintptr(r.Y), uintptr(r.W), uintptr(r.H), 1)
	if !visible {
		procEmbed["ShowWindow"].Call(uintptr(topHwnd), swHide)
		return nil
	}
	procEmbed["ShowWindow"].Call(uintptr(topHwnd), swShowNA)
	return nil
}

// EmbedSurfaceHide 隐藏（换集占位/页面离开时）。
func EmbedSurfaceHide() {
	topMu.Lock()
	defer topMu.Unlock()
	if topHwnd != 0 {
		procEmbed["ShowWindow"].Call(uintptr(topHwnd), swHide)
	}
}

// EmbedSurfaceHwnd 诊断读数。0=未创建。
func EmbedSurfaceHwnd() uintptr {
	topMu.Lock()
	defer topMu.Unlock()
	return uintptr(topHwnd)
}

// EmbedSurfaceClose 销毁（壳退出时）。DestroyWindow 有线程亲和，
// 用 PostMessageW(WM_CLOSE) 投递给创建线程的泵去销毁。
func EmbedSurfaceClose() {
	topMu.Lock()
	if topHwnd == 0 {
		topMu.Unlock()
		return
	}
	h := uintptr(topHwnd)
	topHwnd = 0
	topClosed = true
	topMu.Unlock()
	wmClose := uintptr(0x0010)
	procEmbed["PostMessageW"].Call(h, wmClose, 0, 0)
}
