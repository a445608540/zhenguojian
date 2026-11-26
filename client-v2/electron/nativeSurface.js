/* nativeSurface.js —— Windows 专用视频面：sidecar 托管的顶层 Win32 窗。
 *
 * 为什么不再用 videoSurface.js 的 BaseWindow：实机（Windows 4K/150% 缩放）
 * 对照实验证明 Electron 的 DirectComposition 窗口树无法合成外部进程的 D3D
 * 子窗内容——mpv 渲染窗存在、IsWindowVisible=1、矩形正确，屏幕却全黑；
 * 同一 mpv --wid 嵌入普通 Win32 窗口（记事本对照组）画面正常。
 * 故视频面由 sidecar 直接建普通 Win32 顶层窗（owned：永压主窗之上）：
 *   - ensure：__embed_window_ensure（sidecar 建窗 + playerSvc.SetWid 一气呵成）；
 *   - place：前端量的物理像素（视口相对）+ 主窗内容区 DIP 原点 × scaleFactor
 *     = 屏幕物理像素，__embed_window_bounds 直摆；
 *   - WS_EX_TRANSPARENT 整窗命中穿透 → 鼠标全落回主窗 DOM（控制条/弹幕可点）；
 *   - 最坏情况回退链不变：8s 自动回退 → ForceWindow → mpv 独立窗口。
 * 非 Windows 平台走原 videoSurface.js（X11 链路作者实测过，保持不动）。
 */
'use strict'

const { screen } = require('electron')
const { readHandle } = require('./videoSurface')

/* sidecarCall 由 main.js 注入（callSidecar 定义在那里，避免循环 require）。 */
class NativeSurface {
  constructor(parent, sidecarCall) {
    this.parent = parent
    this.call = sidecarCall
    this.hwnd = 0
    this.last = null // 最近一次有效几何（视口相对，物理像素）
    this.lastShow = false
    this.applyCount = 0
    this.hitBands = { top: 0, bottom: 0 }
    this._onMoved = () => void this.reposition()
    this._onResized = () => void this.reposition()
    this._onMinimized = () => {
      if (this.hwnd) this.call('__embed_window_hide', []).catch(() => {})
    }
    this._onRestored = () => void this.reposition()
    parent.on('moved', this._onMoved)
    parent.on('resized', this._onResized)
    parent.on('minimize', this._onMinimized)
    parent.on('restore', this._onRestored)
  }

  _scale(cb) {
    try {
      return screen.getDisplayMatching(cb).scaleFactor || 1
    } catch {
      return 1
    }
  }

  /* ensure：sidecar 建窗 + SetWid（下一次 mpv spawn 的 --wid 指向视频面）。 */
  async ensure() {
    if (this.hwnd) return true
    const owner = readHandle(this.parent.getNativeWindowHandle())
    if (!owner) return false
    try {
      const raw = await this.call('__embed_window_ensure', [owner])
      this.hwnd = Number(JSON.parse(raw))
    } catch (e) {
      console.error('[nativeSurface] ensure 失败:', e && e.message)
      return false
    }
    return !!this.hwnd
  }

  /* place(relX, relY, relW, relH, show)：与 videoSurface.js 同语义，但换算成
     **屏幕物理像素**（DIP 原点 × scaleFactor + 视口相对物理像素）投喂 sidecar。 */
  async place(relX, relY, relW, relH, show) {
    if (relW < 1 || relH < 1) return false
    if (!(await this.ensure())) return false
    const cb = this.parent.getContentBounds()
    const sc = this._scale(cb)
    const px = Math.round(cb.x * sc) + relX
    const py = Math.round(cb.y * sc) + relY
    const maxXP = Math.round((cb.x + cb.width) * sc)
    const maxYP = Math.round((cb.y + cb.height) * sc)
    const w = Math.min(relW, maxXP - px)
    const h = Math.min(relH, maxYP - py)
    if (w < 1 || h < 1) return false
    this.last = { x: relX, y: relY, w: relW, h: relH }
    this.lastShow = !!show
    try {
      await this.call('__embed_window_bounds', [px, py, w, h, show ? 1 : 0])
    } catch (e) {
      console.error('[nativeSurface] bounds 失败:', e && e.message)
      return false
    }
    this.applyCount += 1
    return true
  }

  async reposition() {
    if (this.hwnd && this.last) {
      await this.place(this.last.x, this.last.y, this.last.w, this.last.h, this.lastShow)
    }
  }

  async hide() {
    if (!this.hwnd) return
    this.lastShow = false
    try {
      await this.call('__embed_window_hide', [])
    } catch {}
  }

  destroy() {
    try {
      this.parent.off('moved', this._onMoved)
      this.parent.off('resized', this._onResized)
      this.parent.off('minimize', this._onMinimized)
      this.parent.off('restore', this._onRestored)
    } catch {}
    this.hwnd = 0
  }

  /* 镜像 Go mpv.HostDebug 的 JSON 形状（徽标/诊断读同一套字段）。
     childVisible 报 lastShow（sidecar 侧的 IsWindowVisible 是我们刚摆的，
     语义等价：正在播=该显示）。 */
  debug() {
    const w = this.last?.w ?? 0
    const h = this.last?.h ?? 0
    return {
      supported: true,
      parentHwnd: this.parent.getNativeWindowHandle?.()
        ? '0x' + readHandle(this.parent.getNativeWindowHandle()).toString(16)
        : 'browserwindow',
      parentClass: 'electron',
      childHwnd: '0x' + (this.hwnd ? this.hwnd.toString(16) : '0'),
      childVisible: this.lastShow,
      childLeft: this.last?.x ?? 0,
      childTop: this.last?.y ?? 0,
      childWidth: w,
      childHeight: h,
      applyCount: this.applyCount,
      lastInX: this.last?.x ?? 0,
      lastInY: this.last?.y ?? 0,
      lastInW: w,
      lastInH: h,
      lastOutVisible: this.lastShow,
      lastOutX: this.last?.x ?? 0,
      lastOutY: this.last?.y ?? 0,
      lastOutW: w,
      lastOutH: h,
      probeX: this.last ? Math.round(this.last.w / 2) : 0,
      probeY: this.last ? Math.round(this.last.h / 2) : 0,
      topAtCenterHwnd: '',
      topAtCenterClass: this.last ? 'zgj-video-surface(win32-owned)' : 'no-probe',
      topIsChild: false,
      topContainsProbe: false,
    }
  }
}

module.exports = { NativeSurface }
