package download

import (
	"context"
	"log"
	"strings"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/source"
)

// mirrorFallback 是「下载源自动回退」的解析入口:给一个失败的下载地址,返回
// (这个地址属于哪个源, 同一核心 + 同一游戏版本在其它源上的候选地址);
// 认不出来的地址返回空。定义成变量是为了单测能替换掉真实网络。
var mirrorFallback = func(ctx context.Context, rawURL, file string) (string, []source.Candidate) {
	ref, ok := source.ParseCoreDownloadURL(rawURL)
	if !ok || strings.TrimSpace(ref.URL) == "" {
		return "", nil
	}
	if strings.TrimSpace(ref.CoreName) == "" && strings.TrimSpace(file) == "" {
		return "", nil // 连「是哪个核心」都推不出来,不猜
	}
	return source.SourceLabel(ref.Source), source.FallbackCandidates(ctx, ref)
}

func switchNotice(fromLabel string, cands []source.Candidate) string {
	if len(cands) == 0 {
		return ""
	}
	if fromLabel == "" {
		fromLabel = "原"
	}
	return "「" + fromLabel + "」源下载失败,已自动切换到「" + cands[0].Source + "」源重试" +
		"(新地址:" + cands[0].URL + ")"
}

// allSourcesFailedMessage 汇总每一次尝试,列出试过哪些源、各自错在哪。
func allSourcesFailedMessage(tried []string) string {
	if len(tried) == 0 {
		return "下载失败(未记录到原因)"
	}
	if len(tried) == 1 {
		return tried[0]
	}
	return "所有下载源均失败:" + strings.Join(tried, ";")
}

// logSwitch 把回退事实写进后端运行日志(用 log.Printf,默认日志级别也要可见)。
func logSwitch(file, fromLabel, fromURL, toLabel, toURL string) {
	log.Printf("下载源自动回退: %s 在「%s」失败(%s),切换到「%s」重试(%s)",
		file, fromLabel, fromURL, toLabel, toURL)
}

// sourceLabelOf 尽量说出一个下载地址属于哪个源;认不出来就报「自定义地址」。
func sourceLabelOf(rawURL string) string {
	if ref, ok := source.ParseCoreDownloadURL(rawURL); ok {
		return source.SourceLabel(ref.Source)
	}
	return "自定义地址"
}

// joinNotice 把新提示追加到已有提示后面(任务上只有一个 Notice 字段)。
func joinNotice(old, add string) string {
	old, add = strings.TrimSpace(old), strings.TrimSpace(add)
	switch {
	case add == "":
		return old
	case old == "":
		return add
	default:
		return old + ";" + add
	}
}

// otherSourceLabel 返回「另一个已实现的下载源」的展示名(创云镜像 ↔ FastMirror)。
func otherSourceLabel(from string) string {
	if from == source.SourceLabel("fastmirror") {
		return source.SourceLabel("coreyun")
	}
	return source.SourceLabel("fastmirror")
}
