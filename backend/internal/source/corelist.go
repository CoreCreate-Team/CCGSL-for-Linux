package source

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/config"
)

// 本文件是「核心下载」页列表的取数入口,消掉三类重复开销:
//  1. 每次进页面都回源 —— 命中内存缓存直接出列表,过期后先用旧值、后台再刷新;
//  2. 同一源被并发打开时重复回源 —— 单飞:同一个源同时只有一次上游请求;
//  3. 上游是死 IP 时每个请求都等满拨号超时 —— 失败冷却(源健康度):冷却中的源不再拨号,
//     并在后台预热备选源,让前端的可见回退是瞬时的。
//
// 语义底线「显式选择优先」:用户选了哪个源,这一发就只服务那个源自己的列表 ——
// 绝不拿另一个源的列表顶替(界面只读 cores 字段,顶替会让「选中的源」和「渲染出来的
// 核心列表」对不上:名字集是不同的,后续 /api/versions、/api/builds 仍按选中的源查)。
// 请求源失败时就如实返回错误,由前端既有的回退逻辑做**可见**的切换(DownloadPage.vue)。

const (
	srcCoreYun    = "CoreYun"
	srcFastMirror = "FastMirror"
)

var (
	// coreListTTL 是「新鲜窗口」:窗口内直接用内存里的列表,一个上游请求都不发。
	// 与桌面版 CCGSLBedrock 的落盘缓存同量级(10 分钟)。变量而非常量:单测压到毫秒级。
	coreListTTL = 10 * time.Minute
	// coreFetchBudget 是单次上游请求的硬上限,保证后台刷新/冷取不会留下悬挂 goroutine。
	coreFetchBudget = 12 * time.Second
	// coreWaitSlack 是冷路径等待上界的余量:等待 timer = coreFetchBudget + coreWaitSlack。
	// 正常情况下取数自己的 coreFetchBudget 先到,这个 timer 只是**结构性兜底** ——
	// 保证 select 永远有一个必定就绪的 arm,任何状态组合下都不会无界阻塞。
	coreWaitSlack = 2 * time.Second
	// coreSourceCooldown 是失败冷却时长,与桌面版 CCGSLIconCache 的 kFailCooldownMs 对齐(5 分钟)。
	coreSourceCooldown = 5 * time.Minute
	// coreSourceFailThreshold 是判定「这个源挂了」的连续失败次数。
	//
	// 取 2(而不是 1)的理由:阈值为 1 时**一次**瞬时上游抖动(CDN 502、本机网络瞬断、
	// 单次超时)就会让这个源进入 5 分钟冷却 —— 期间它一次都不会再被拨号,用户只能看到
	// 另一个源的列表(前端会可见地切过去并把选择写回设置)。取 2 后,单次抖动只是这一次
	// 请求失败(前端可见地回退,下一次打开仍会重新试用户选的源),只有**连续两次**失败
	// ——死 IP 的形态(每次都要等满拨号超时)—— 才把它冷却掉。
	// 代价:一个彻底死掉的镜像在冷却生效前会多付一次拨号超时;冷却生效后每次打开都是
	// 立刻返回的可读错误,不再拨号。
	coreSourceFailThreshold = 2
)

// CoreList 是核心列表的一次查询结果(附带本次实际服务的源与缓存状态)。
type CoreList struct {
	Cores  []Core
	Source string // 本次服务请求的源:恒等于归一化后的**请求源**(不再用备选源顶替)
	Cached bool   // 结果来自内存(没有等上游)
	Stale  bool   // 用的是过期缓存,后台刷新已触发
}

// 内存缓存:每个源一条(键是内部源名),值是上一次成功取回的核心列表。
// 列表页与回退路径共用它(回退路径从同一份数据里投影出 ID/Name)。
var (
	coreListCacheMu sync.Mutex
	coreListCache   = map[string]coreListEntry{}
)

type coreListEntry struct {
	cores []Core
	at    time.Time
}

func coreListGet(src string) (coreListEntry, bool) {
	coreListCacheMu.Lock()
	defer coreListCacheMu.Unlock()
	e, ok := coreListCache[src]
	return e, ok
}

func coreListPut(src string, cores []Core) {
	coreListCacheMu.Lock()
	coreListCache[src] = coreListEntry{cores: cores, at: nowTime()}
	coreListCacheMu.Unlock()
}

// ListCores 是核心列表的唯一入口:cached 优先 → 过期则先出旧值并后台刷新 → 冷路径只服务请求源。
func ListCores(ctx context.Context, requested string) (CoreList, error) {
	src := canonicalSource(requested)
	if e, ok := coreListGet(src); ok && len(e.cores) > 0 {
		if nowTime().Sub(e.at) < coreListTTL {
			return CoreList{Cores: e.cores, Source: src, Cached: true}, nil
		}
		// 过期:旧值先出列表(不阻塞这次打开),后台单飞刷新;刷新失败保留旧值。
		refreshCoreListAsync(src)
		return CoreList{Cores: e.cores, Source: src, Cached: true, Stale: true}, nil
	}
	return coreListCold(ctx, src)
}

// coreListCold 是「本机没有该源缓存」的路径。三条分支都**不替换数据**:
//   - 请求源健康:只等服务它自己(有界等待),绝不因为慢就换成另一个源;
//   - 请求源在冷却里:不拨号、也不拿备选源的数据顶替,立刻给出可读失败,
//     由前端做可见的切换;
//   - 两个源都在冷却里:同样立刻给出可读失败。
//
// 备选源只在**后台预热**(不参与本次结果):前端拿到错误后会切到备选源,
// 那时它的列表已经在缓存里,切换是瞬时的(且界面显示的源与列表始终一致)。
func coreListCold(ctx context.Context, src string) (CoreList, error) {
	other := otherCoreSource(src)
	srcBad, otherBad := sourceUnhealthy(src), sourceUnhealthy(other)
	if !otherBad {
		// 只在对方健康时预热:冷却中的源不该被白白拨号。
		refreshCoreListAsync(other)
	}
	switch {
	case srcBad && otherBad:
		// 两个源都在冷却里:直接给出可读失败,不再白等两次拨号超时。
		return CoreList{}, fmt.Errorf("两个镜像源都处于失败冷却中(%s),请稍后重试",
			formatCooldown(src, other))
	case srcBad:
		return CoreList{}, fmt.Errorf("「%s」源处于失败冷却中(连续 %d 次失败后冷却 %v),已跳过不再拨号;"+
			"请稍后重试,或切换到「%s」",
			SourceLabel(src), coreSourceFailThreshold, coreSourceCooldown, SourceLabel(other))
	default:
		return coreListWait(ctx, src)
	}
}

// coreListWait 只等服务请求的那个源,并且是**结构性有界**的:
// select 里永远有一个必然就绪的 arm(deadline timer),所以无论上游、单飞任务、
// 还是别的 goroutine 处于什么状态,调用方都不可能无界阻塞。
//
// 这是对一次发布的阻塞缺陷的修复:旧实现只在备选源健康时才启动它的 goroutine,
// 而请求源失败后 select 里就只剩「另一个 channel」和 ctx —— 备选源在冷却中时那个
// channel 永远不会有值、ctx 又是 http 请求自己的(客户端不主动断开就不会取消),
// 于是请求无限期挂住(coreFetchBudget 也管不到那个循环)。
func coreListWait(ctx context.Context, src string) (CoreList, error) {
	if err := ctx.Err(); err != nil { // 已经取消的 ctx:立刻返回,不启动任何取数
		return CoreList{}, err
	}
	reqCh := make(chan coreFetchResult, 1) // 缓冲:调用方提前返回也不会卡住发送方
	go func() { reqCh <- coreListFromSource(src) }()

	// 取数自己就有 coreFetchBudget 上限(单飞任务内部),正常情况下错误会先到;
	// 这个 timer 是兜底:它必定触发,所以这个 select 不存在「永远等不到」的组合。
	wait := coreFetchBudget + coreWaitSlack
	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case r := <-reqCh:
		if r.err != nil {
			return CoreList{}, r.err
		}
		return CoreList{Cores: r.cores, Source: src, Cached: r.cached, Stale: r.stale}, nil
	case <-ctx.Done():
		return CoreList{}, ctx.Err()
	case <-timer.C:
		return CoreList{}, fmt.Errorf("获取「%s」核心列表超时(等待 %v 仍无结果): %w",
			SourceLabel(src), wait, context.DeadlineExceeded)
	}
}

// coreFetchResult 是一次「取某个源的核心列表」的结果。
type coreFetchResult struct {
	cores  []Core
	err    error
	cached bool
	stale  bool
}

// coreListFromSource 取某个源的列表:未过期缓存直接命中,否则单飞回源;
// 回源失败但有旧值时先给旧值(不丢上一次的好数据)。
func coreListFromSource(src string) coreFetchResult {
	if e, ok := coreListGet(src); ok && len(e.cores) > 0 && nowTime().Sub(e.at) < coreListTTL {
		return coreFetchResult{cores: e.cores, cached: true}
	}
	r := fetchCoreList(src)
	if r.err != nil {
		if e, ok := coreListGet(src); ok && len(e.cores) > 0 {
			return coreFetchResult{cores: e.cores, cached: true, stale: true}
		}
	}
	return r
}

type coreListCall struct {
	done  chan struct{}
	cores []Core
	err   error
}

var (
	coreListFlightMu sync.Mutex
	coreListFlight   = map[string]*coreListCall{}
)

// fetchCoreList 回源取列表(单飞:同一个源同时最多一次上游请求)。
// 结果写进缓存并更新源健康度;失败**不清缓存**,让上一次的好列表继续可用。
func fetchCoreList(src string) coreFetchResult {
	coreListFlightMu.Lock()
	if c, ok := coreListFlight[src]; ok {
		coreListFlightMu.Unlock()
		<-c.done
		return coreFetchResult{cores: c.cores, err: c.err}
	}
	c := &coreListCall{done: make(chan struct{})}
	coreListFlight[src] = c
	coreListFlightMu.Unlock()

	// 结果要进缓存给后续请求复用,所以不绑在单个请求的 ctx 上(客户端断开也让它拉完),
	// 但必须有硬上限,否则死上游会留下悬挂的 goroutine。
	ctx, cancel := context.WithTimeout(context.Background(), coreFetchBudget)
	defer cancel()
	cores, err := coreListUpstream(ctx, src)

	if err == nil && len(cores) > 0 {
		coreListPut(src, cores)
	}
	if err == nil {
		noteSourceSuccess(src)
	} else {
		noteSourceFailure(src, err)
	}

	c.cores, c.err = cores, err
	close(c.done) // 先写后关:等待方靠这个 close 建立 happens-before
	coreListFlightMu.Lock()
	delete(coreListFlight, src)
	coreListFlightMu.Unlock()
	return coreFetchResult{cores: cores, err: err}
}

// refreshCoreListAsync 在后台单飞地把某个源的列表弄进缓存:每个源最多一个刷新 goroutine,
// 缓存还新鲜就直接返回(一个上游请求都不发)。两个用途共用它:
//   - 冷/过期路径的刷新(缓存过期时先出旧值,后台换新);
//   - 冷路径对**备选源**的预热:请求源失败时前端会可见地切到备选源,提前预热
//     让那次切换直接命中缓存(而不是再等一个上游往返)。
//
// 失败的语义与列表页一致:失败保留旧值、只记一次源健康度。
func refreshCoreListAsync(src string) {
	if sourceUnhealthy(src) {
		return // 冷却中不重试;冷却到期后下一次冷/过期读会自动恢复
	}
	if e, ok := coreListGet(src); ok && len(e.cores) > 0 && nowTime().Sub(e.at) < coreListTTL {
		return // 缓存还新鲜:不需要回源(也保证预热不会变成额外的上游调用)
	}
	coreListRefreshMu.Lock()
	if coreListRefreshing[src] {
		coreListRefreshMu.Unlock()
		return
	}
	coreListRefreshing[src] = true
	coreListRefreshMu.Unlock()
	go func() {
		defer func() {
			coreListRefreshMu.Lock()
			delete(coreListRefreshing, src)
			coreListRefreshMu.Unlock()
		}()
		runCoreListRefresh(src)
	}()
}

// runCoreListRefresh 是一次后台刷新的执行体(单飞守卫在 refreshCoreListAsync 里,这里不再判重)。
// 单独成函数有两个理由:
//  1. 刷新体的**进入/退出**因此是可观测的(coreListRefreshObserver):单飞要保护的不变量是
//     「同一个源同时最多一个刷新」,而 coreListRefreshing 是「每源一位」的表 —— 它结构上
//     表示不了同源并发,拿它的**条数**判定只能数出「几个不同的源」(冷路径会故意预热备选源,
//     于是两个不同的源同时刷新是设计内的,不是缺陷);
//  2. 测试可以直接并发驱动它,故意造出「同源并发刷新」的禁止态,证明基于观测点的断言不是同义反复。
func runCoreListRefresh(src string) {
	if ob := coreListRefreshObserver; ob != nil {
		ob(src, +1)
		defer ob(src, -1) // 用局部变量:进入/退出必须成对,不能被中途改写弄成不平衡
	}
	if r := fetchCoreList(src); r.err != nil {
		config.Debugf("核心列表后台刷新 %s 失败(继续用上一次的列表): %v", src, r.err)
	}
}

var (
	coreListRefreshMu  sync.Mutex
	coreListRefreshing = map[string]bool{}
	// coreListRefreshObserver 只给测试用:非 nil 时,每个刷新体的进入/退出各回调一次
	// (delta = +1 进入、-1 退出)。生产路径恒为 nil —— 回调不发生,行为与没有它时完全一致。
	coreListRefreshObserver func(src string, delta int)
)

func coreListUpstream(ctx context.Context, src string) ([]Core, error) {
	if src == srcFastMirror {
		return FastMirrorTypes(ctx)
	}
	return CoreYunTypes(ctx)
}

// ---- 源健康度(失败冷却 / 熔断) ----

type sourceHealthState struct {
	fails     int
	openUntil time.Time // 零值 = 健康
}

var (
	sourceHealthMu sync.Mutex
	sourceHealth   = map[string]*sourceHealthState{}
)

// sourceUnhealthy 报告某个源是否还在失败冷却里(冷却到期后自动放行 = 半开重试)。
func sourceUnhealthy(src string) bool {
	sourceHealthMu.Lock()
	defer sourceHealthMu.Unlock()
	st := sourceHealth[src]
	return st != nil && nowTime().Before(st.openUntil)
}

// noteSourceFailure 记一次失败:连续失败达到阈值就冷却一段时间,期间直接跳过这个源。
func noteSourceFailure(src string, err error) {
	sourceHealthMu.Lock()
	st := sourceHealth[src]
	if st == nil {
		st = &sourceHealthState{}
		sourceHealth[src] = st
	}
	st.fails++
	opened := false
	if st.fails >= coreSourceFailThreshold && !nowTime().Before(st.openUntil) {
		st.openUntil = nowTime().Add(coreSourceCooldown)
		opened = true
	}
	fails := st.fails
	sourceHealthMu.Unlock()
	if opened {
		config.Debugf("下载源 %s 连续失败 %d 次,冷却 %v 内不再请求它: %v",
			SourceLabel(src), fails, coreSourceCooldown, err)
	}
}

// noteSourceSuccess 记一次成功:清零失败计数并解除冷却。
func noteSourceSuccess(src string) {
	sourceHealthMu.Lock()
	delete(sourceHealth, src)
	sourceHealthMu.Unlock()
}

// formatCooldown 把冷却中的源名拼成可读提示。
func formatCooldown(src, other string) string {
	names := make([]string, 0, 2)
	for _, s := range []string{src, other} {
		if sourceUnhealthy(s) {
			names = append(names, SourceLabel(s))
		}
	}
	if len(names) == 0 {
		return "未知"
	}
	return strings.Join(names, "、")
}

// ---- 归一化 ----

// canonicalSource 把界面/配置里的源标识归一成内部名(CoreYun / FastMirror);
// 与 handler 的判定口径一致:只有 fastmirror 走 FastMirror,其余一律创云。
func canonicalSource(src string) string {
	if strings.EqualFold(strings.TrimSpace(src), "fastmirror") {
		return srcFastMirror
	}
	return srcCoreYun
}

func otherCoreSource(src string) string {
	if canonicalSource(src) == srcFastMirror {
		return srcCoreYun
	}
	return srcFastMirror
}

// nowTime 独立成变量便于测试注入(与 nowUnix 同一做法)。
var nowTime = time.Now
