//go:build !windows

package mpv

// embedhost_top_stub.go：顶层视频面窗的非 Windows 桩（与 embed_stub.go 同理——
// 桌面嵌入仅 Windows 有真实现，交叉编译保持通过）。调用方 PlayerAttach
// 据报错回 embedded:false，mpv 走独立窗路径。

import "errors"

// EnsureEmbedSurfaceTop 非 Windows 恒失败。
func EnsureEmbedSurfaceTop(owner uintptr) (uintptr, error) {
	return 0, errors.New("mpv: 顶层视频面窗仅支持 Windows")
}

// EmbedSurfaceBounds 非 Windows 无操作。
func EmbedSurfaceBounds(x, y, w, h int, show bool) error { return nil }

// EmbedSurfaceHide 非 Windows 无操作。
func EmbedSurfaceHide() {}

// EmbedSurfaceHwnd 非 Windows 恒 0。
func EmbedSurfaceHwnd() uintptr { return 0 }

// EmbedSurfaceClose 非 Windows 无操作。
func EmbedSurfaceClose() {}
