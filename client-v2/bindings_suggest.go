package main

// 搜索联想与切集预缓冲绑定 —— 对齐 v1 core_client.suggestions/preload。

import (
	"zhenguojian/client-v2/internal/native"
)

// Suggest 返回红果联想词 data JSON（含 items:[]string 形状以核心为准）。
func (a *App) Suggest(query string) (string, error) {
	data, err := native.Suggestions(query)
	if err != nil {
		return "", err
	}
	return marshalJSON(data)
}

// PreloadEpisode 预热下一集，**后台执行、立即返回**：
// ① resolve 结果写 planCache（连播切集秒开——hongguo 指纹链路单次 15~60s）；
// ② v1 的片头预热（native.Preload）尽力而为跟着跑。
// 为什么不能同步等：实机实证 native.Preload 对 CENC 加密内容会长时间挂住
// （RPC 不返回、占并发槽），而前端本就把预缓冲当 fire-and-forget。
// 全部失败静默（v1 语义：预缓冲不影响播放；真切集时 Resolve 未命中缓存
// 自然现解析，只是慢）。
func (a *App) PreloadEpisode(dramaJSON, chapterJSON string, index, quality int) (string, error) {
	drama, err := unmarshalObject(dramaJSON)
	if err != nil {
		return "", err
	}
	chapter, err := unmarshalObject(chapterJSON)
	if err != nil {
		return "", err
	}
	cache := a.planCache
	go func() {
		defer func() { _ = recover() }() // 预热路径任何 panic 不能炸穿 sidecar
		if cache != nil {
			dramaID, _ := drama["id"].(string)
			if elapsed, err := cache.warmFromMaps(drama, chapter, index, quality, dramaID); err == nil {
				appLogEvent("preload: ep=%d plan 已入缓存（解析 %v）", index, elapsed)
			} else {
				appLogEvent("preload: ep=%d 预解析失败（不影响播放）: %v", index, err)
			}
		}
		_, _ = native.Preload(drama, chapter, index, quality) // 片头预热，尽力而为
	}()
	return marshalJSON(map[string]any{"started": true})
}
