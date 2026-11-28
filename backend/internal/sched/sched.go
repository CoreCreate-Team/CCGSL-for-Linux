// Package sched 实现应用内计划任务(与 Windows 版 CCGSLCron 对齐):
// 四种触发方式(cron / 输出匹配 pattern / 间隔 interval / 延时单次 once),
// 四种动作(发送指令 / 保存存档 / 关闭服务器 / 开启服务器),不依赖系统 cron。
package sched

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CoreCreate-Team/CCGSL-for-Linux/backend/internal/server"
)

// Extra 保存触发器的附加状态。
type Extra struct {
	IntervalSeconds int   `json:"interval_seconds,omitempty"`
	NextDue         int64 `json:"next_due,omitempty"`
	RunAt           int64 `json:"run_at,omitempty"`
	Executed        bool  `json:"executed,omitempty"`
	ExecutedAt      int64 `json:"executed_at,omitempty"`
}

type Task struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Server  string `json:"server_name"`
	Type    string `json:"type"`    // cron | pattern | interval | once
	Cron    string `json:"cron"`    // type=cron:分 时 日 月 周
	Pattern string `json:"pattern"` // type=pattern:输出匹配正则
	Action  string `json:"action"`  // command | save | stop | start
	Value   string `json:"value"`   // action=command 时的指令
	Enabled bool   `json:"enabled"`
	LastRun int64  `json:"last_run,omitempty"`
	Extra   Extra  `json:"extra_data,omitempty"`

	// 兼容旧字段(读取时迁移,写出时保留为空)。
	Command string `json:"command,omitempty"`

	// enabledSet 记录这条任务是**从 JSON 解出来的、且请求里给了 enabled 键**(不落盘):
	// 省略该键时保持既有语义(默认启用 —— Web UI 的「新建任务」从不发这个键),
	// 显式 false 才存为休眠。落盘格式不变(enabled 仍是普通 bool)。
	enabledSet bool
}

// UnmarshalJSON 顺便记住 enabled 键在不在(见 enabledSet)。
// 键在不在只有解码这一层知道,Add/Import 拿到的是已经丢掉这个信息的 Task。
func (t *Task) UnmarshalJSON(b []byte) error {
	type taskJSON Task // 去掉本方法,避免递归
	var raw struct {
		*taskJSON
		Enabled *bool `json:"enabled"`
	}
	raw.taskJSON = (*taskJSON)(t)
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw.Enabled != nil {
		t.Enabled = *raw.Enabled
		t.enabledSet = true
	}
	return nil
}

// View 是列表返回的视图(带下次执行时间)。
type View struct {
	Task
	NextRun  int64  `json:"next_run,omitempty"`
	Trigger  string `json:"trigger_text"`
	ActionTx string `json:"action_text"`
}

// serverAPI 是调度器对服务器管理器的最小依赖面(测试可注入假实现;*server.Manager 天然满足)。
type serverAPI interface {
	List() []server.Record
	Send(name, line string) error
	Stop(name string) error
	Start(name string) error
	Subscribe(ctx context.Context, name string) (<-chan []byte, []byte, bool)
}

// sub 是一条控制台输出订阅。
type sub struct {
	ch     <-chan []byte
	cancel context.CancelFunc
}

type Scheduler struct {
	mu      sync.Mutex
	tasks   []Task
	path    string
	svc     serverAPI
	stop    chan struct{}
	stopped bool
	// 输出匹配订阅:server -> 当前订阅(通道死亡时由 consume 自己摘掉)
	subs map[string]*sub
	// 上次匹配触发时间(避免同一段输出重复触发):taskID -> unix
	lastPattern map[string]int64
	// appJobs 是**应用级周期任务**(与任何服务器无关的面板级日程,如云存档的自动备份定时器):
	// 借这条既有 tick 与它的生命周期,不为每一件事各起一条调度 goroutine。
	// name -> job(同名覆盖;幂等登记)。
	appJobs map[string]*appJob
}

// appJob 是一个应用级周期任务。
type appJob struct {
	every   time.Duration
	run     func(now time.Time)
	nextDue int64 // 下次到期(unix 纳秒);0 = 还没算过(首次不立刻跑)
	// running 保证同一个 job 不重入:上一次还在跑 ⇒ 这一次直接跳过(不排队)。
	running bool
}

func New(dataDir string, svc serverAPI) *Scheduler {
	s := &Scheduler{
		path:        filepath.Join(dataDir, "Scheduler.json"),
		svc:         svc,
		stop:        make(chan struct{}),
		subs:        map[string]*sub{},
		lastPattern: map[string]int64{},
		appJobs:     map[string]*appJob{},
	}
	s.load()
	go s.tick()
	return s
}

func (s *Scheduler) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var tasks []Task
	if json.Unmarshal(raw, &tasks) != nil {
		return
	}
	// 旧格式迁移:cron+command → type=cron,action=command,value=command。
	for i := range tasks {
		t := &tasks[i]
		if t.Type == "" {
			t.Type = "cron"
		}
		if t.Action == "" {
			if t.Command != "" {
				t.Action, t.Value = "command", t.Command
			} else {
				t.Action = "command"
			}
		}
		if t.Value == "" && t.Command != "" {
			t.Value = t.Command
		}
		t.Command = ""
	}
	s.tasks = tasks
}

// saveLocked publishes a complete document while the caller holds s.mu. Keeping
// mutation, snapshot and publication in one transaction prevents an older save
// from overwriting a newer acknowledged change. Readers see old or new JSON,
// never the truncated file produced by concurrent os.WriteFile calls.
func (s *Scheduler) saveLocked() error {
	b, err := json.MarshalIndent(s.tasks, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".Scheduler-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}

func (s *Scheduler) List() []Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Task(nil), s.tasks...)
}

// Views 返回带触发/动作文案与下次执行时间的任务列表(可按服务器过滤)。
func (s *Scheduler) Views(serverName string) []View {
	s.mu.Lock()
	tasks := append([]Task(nil), s.tasks...)
	s.mu.Unlock()
	now := time.Now()
	out := make([]View, 0, len(tasks))
	for _, t := range tasks {
		if serverName != "" && t.Server != serverName {
			continue
		}
		v := View{Task: t, Trigger: TriggerText(t), ActionTx: ActionText(t)}
		switch t.Type {
		case "cron":
			if nr, ok := NextRun(t.Cron, now); ok {
				v.NextRun = nr.Unix()
			}
		case "interval":
			if t.Extra.NextDue > 0 {
				v.NextRun = t.Extra.NextDue
			}
		case "once":
			if !t.Extra.Executed {
				v.NextRun = t.Extra.RunAt
			}
		}
		out = append(out, v)
	}
	return out
}

// TriggerText 返回触发方式文案(与 Windows 版一致)。
func TriggerText(t Task) string {
	switch t.Type {
	case "pattern":
		return "输出匹配: " + t.Pattern
	case "interval":
		return fmt.Sprintf("每 %d 秒", t.Extra.IntervalSeconds)
	case "once":
		if t.Extra.RunAt > 0 {
			return "单次 " + time.Unix(t.Extra.RunAt, 0).Format("2006-01-02 15:04")
		}
		return "单次"
	default:
		return "Cron: " + t.Cron
	}
}

// ActionText 返回动作文案(与 Windows 版一致)。
func ActionText(t Task) string {
	switch t.Action {
	case "save":
		return "保存存档"
	case "stop":
		return "关闭服务器"
	case "start":
		return "开启服务器"
	default:
		return "发送指令 " + t.Value
	}
}

// normalize 校验并补全任务字段。
func normalize(t *Task) error {
	t.Server = strings.TrimSpace(t.Server)
	t.Name = strings.TrimSpace(t.Name)
	t.Type = strings.TrimSpace(strings.ToLower(t.Type))
	if t.Type == "" {
		t.Type = "cron"
	}
	t.Action = strings.TrimSpace(strings.ToLower(t.Action))
	if t.Action == "" {
		t.Action = "command"
	}
	// 兼容旧版/旧客户端:command 字段即 command 动作的指令内容。
	if strings.TrimSpace(t.Value) == "" && strings.TrimSpace(t.Command) != "" {
		t.Value = strings.TrimSpace(t.Command)
	}
	t.Command = ""
	if t.Server == "" {
		return fmt.Errorf("缺少 server_name")
	}
	switch t.Action {
	case "command", "save", "stop", "start":
	default:
		return fmt.Errorf("动作无效: %s(command/save/stop/start)", t.Action)
	}
	if t.Action == "command" && strings.TrimSpace(t.Value) == "" {
		return fmt.Errorf("发送指令动作需要填写指令内容")
	}
	switch t.Type {
	case "cron":
		t.Cron = strings.TrimSpace(t.Cron)
		if !ValidCron(t.Cron) {
			return fmt.Errorf("cron 需五段: 分 时 日 月 周")
		}
	case "pattern":
		if strings.TrimSpace(t.Pattern) == "" {
			return fmt.Errorf("输出匹配需要填写正则")
		}
		if _, err := regexp.Compile(t.Pattern); err != nil {
			return fmt.Errorf("正则无效: %v", err)
		}
	case "interval":
		if t.Extra.IntervalSeconds <= 0 {
			return fmt.Errorf("间隔秒数需大于 0")
		}
	case "once":
		if t.Extra.RunAt <= 0 {
			return fmt.Errorf("单次任务需要指定执行时间")
		}
	default:
		return fmt.Errorf("触发方式无效: %s(cron/pattern/interval/once)", t.Type)
	}
	return nil
}

func (s *Scheduler) Add(t Task) (Task, error) {
	if err := normalize(&t); err != nil {
		return Task{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t.ID = fmt.Sprintf("t%d", time.Now().UnixNano())
	if !t.enabledSet {
		// 请求里没有 enabled 键 ⇒ 保持既有默认:启用(Web UI 的新建表单不发这个键)。
		t.Enabled = true
	}
	t.LastRun = 0
	t.Extra.Executed = false
	s.tasks = append(s.tasks, t)
	if err := s.saveLocked(); err != nil {
		s.tasks = s.tasks[:len(s.tasks)-1]
		return Task{}, err
	}
	return t, nil
}

// Update 更新已有任务(编辑)。
func (s *Scheduler) Update(id string, t Task) error {
	if err := normalize(&t); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID != id {
			continue
		}
		t.ID = id
		t.LastRun = s.tasks[i].LastRun
		t.Enabled = s.tasks[i].Enabled
		if t.Type != "once" {
			t.Extra.Executed = false
		}
		previous := s.tasks[i]
		s.tasks[i] = t
		if err := s.saveLocked(); err != nil {
			s.tasks[i] = previous
			return err
		}
		return nil
	}
	return fmt.Errorf("任务不存在: %s", id)
}

func (s *Scheduler) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.tasks {
		if t.ID == id {
			previous := append([]Task(nil), s.tasks...)
			s.tasks = append(s.tasks[:i], s.tasks[i+1:]...)
			if err := s.saveLocked(); err != nil {
				s.tasks = previous
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("任务不存在: %s", id)
}

func (s *Scheduler) SetEnabled(id string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			previous := s.tasks[i].Enabled
			s.tasks[i].Enabled = enabled
			if err := s.saveLocked(); err != nil {
				s.tasks[i].Enabled = previous
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("任务不存在: %s", id)
}

// Import 批量导入任务(覆盖或追加由 replace 决定)。
func (s *Scheduler) Import(serverName string, tasks []Task, replace bool) (int, error) {
	if serverName == "" {
		return 0, fmt.Errorf("缺少 server_name")
	}
	for i := range tasks {
		tasks[i].Server = serverName
		if err := normalize(&tasks[i]); err != nil {
			return 0, fmt.Errorf("第 %d 条任务无效: %v", i+1, err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := append([]Task(nil), s.tasks...)
	if replace {
		kept := s.tasks[:0]
		for _, t := range s.tasks {
			if t.Server != serverName {
				kept = append(kept, t)
			}
		}
		s.tasks = kept
	}
	now := time.Now().UnixNano()
	for i := range tasks {
		tasks[i].ID = fmt.Sprintf("t%d", now+int64(i))
		if !tasks[i].enabledSet {
			// 与 Add 同一条:导入的每条任务各自看 enabled 键在不在。
			tasks[i].Enabled = true
		}
		s.tasks = append(s.tasks, tasks[i])
	}
	if err := s.saveLocked(); err != nil {
		s.tasks = previous
		return 0, err
	}
	return len(tasks), nil
}

// RegisterAppJob 登记一个**应用级周期任务**(与服务器任务表无关,也不落盘):
// 它只借调度器的 tick(周期判定)与生命周期(Close 之后不再跑)。
//
// 约定(与任务表的 interval 同一条):首次登记**不会**立刻跑 —— 先记下一次到期,
// 到点才跑;上一次还在跑 ⇒ 这一次直接跳过(不排队、不重入)。
// 任务体在**自己的 goroutine**里跑:一次长动作(如云存档自动备份要上传几分钟)
// 绝不许把这条 tick 卡住 —— 卡住就等于把全部计划任务一起推迟。
func (s *Scheduler) RegisterAppJob(name string, every time.Duration, run func(now time.Time)) {
	if strings.TrimSpace(name) == "" || every <= 0 || run == nil {
		return
	}
	s.mu.Lock()
	if s.appJobs == nil {
		s.appJobs = map[string]*appJob{}
	}
	s.appJobs[name] = &appJob{every: every, run: run}
	s.mu.Unlock()
}

// AppJobNames 返回已登记的应用级任务名(诊断/自测用;稳定序)。
func (s *Scheduler) AppJobNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.appJobs))
	for name := range s.appJobs {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// runAppJobs 判定这一 tick 有哪些应用级任务到期,并在各自的 goroutine 里跑。
func (s *Scheduler) runAppJobs(now time.Time) {
	s.mu.Lock()
	pending := make([]*appJob, 0, len(s.appJobs))
	for _, j := range s.appJobs {
		if j.nextDue == 0 {
			j.nextDue = now.Add(j.every).UnixNano() // 首次不立刻跑
			continue
		}
		if now.UnixNano() < j.nextDue {
			continue
		}
		j.nextDue = now.Add(j.every).UnixNano()
		if j.running {
			continue // 不可重入:上一次还没跑完(不排队)
		}
		j.running = true
		pending = append(pending, j)
	}
	s.mu.Unlock()
	for _, job := range pending {
		go func(job *appJob) {
			defer func() {
				// 任何异常都不许逃逸(逃出去就是整个进程退出),而且**必须**复位不可重入标记。
				if r := recover(); r != nil {
					log.Printf("[CCGSL] 应用级计划任务异常(已接住): %v", r)
				}
				s.finishAppJob(job)
			}()
			job.run(now)
		}(job)
	}
}

// finishAppJob 复位不可重入标记(由 runAppJobs 起的任务体在退出时调用,panic 也要走到)。
func (s *Scheduler) finishAppJob(job *appJob) {
	s.mu.Lock()
	job.running = false
	s.mu.Unlock()
}

// Close 停止调度器。
func (s *Scheduler) Close() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	close(s.stop)
	for _, sub := range s.subs {
		sub.cancel()
	}
	s.subs = map[string]*sub{}
	s.mu.Unlock()
}

// ValidCron 校验五段 cron。
func ValidCron(c string) bool {
	return len(strings.Fields(c)) == 5
}

func matchField(field string, val int) bool {
	if field == "*" {
		return true
	}
	for _, seg := range strings.Split(field, ",") {
		if seg == "" {
			continue
		}
		if strings.HasPrefix(seg, "*/") {
			if n, err := strconv.Atoi(seg[2:]); err == nil && n > 0 && val%n == 0 {
				return true
			}
			continue
		}
		if strings.Contains(seg, "-") {
			parts := strings.SplitN(seg, "-", 2)
			lo, e1 := strconv.Atoi(parts[0])
			hi, e2 := strconv.Atoi(parts[1])
			if e1 == nil && e2 == nil && val >= lo && val <= hi {
				return true
			}
			continue
		}
		if n, err := strconv.Atoi(seg); err == nil && n == val {
			return true
		}
	}
	return false
}

// matches 判断任务是否在当前时刻触发(分钟粒度)。
func matches(cron string, now time.Time) bool {
	parts := strings.Fields(cron)
	if len(parts) != 5 {
		return false
	}
	return matchField(parts[0], now.Minute()) &&
		matchField(parts[1], now.Hour()) &&
		matchField(parts[2], now.Day()) &&
		matchField(parts[3], int(now.Month())) &&
		matchField(parts[4], int(now.Weekday()))
}

// NextRun 计算 cron 表达式的下次触发时间(分钟粒度,最多向前找 366 天)。
func NextRun(cron string, from time.Time) (time.Time, bool) {
	if !ValidCron(cron) {
		return time.Time{}, false
	}
	t := from.Truncate(time.Minute).Add(time.Minute)
	limit := t.Add(366 * 24 * time.Hour)
	for t.Before(limit) {
		if matches(cron, t) {
			return t, true
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}, false
}

func (s *Scheduler) execute(t Task) {
	switch t.Action {
	case "save":
		_ = s.svc.Send(t.Server, "save-all")
	case "stop":
		_ = s.svc.Stop(t.Server)
	case "start":
		_ = s.svc.Start(t.Server)
	default:
		_ = s.svc.Send(t.Server, t.Value)
	}
}

func (s *Scheduler) tick() {
	// 每秒探测:interval/once 需要秒级精度,cron 按分钟去重。
	lastMin := time.Now().Minute()
	for {
		select {
		case <-s.stop:
			return
		case <-time.After(time.Second):
			now := time.Now()
			nowSecs := now.Unix()
			s.ensureSubscriptions()
			s.runAppJobs(now)
			s.mu.Lock()
			tasks := append([]Task(nil), s.tasks...)
			s.mu.Unlock()
			dirty := false
			for i := range tasks {
				t := tasks[i]
				if !t.Enabled {
					continue
				}
				switch t.Type {
				case "cron":
					if now.Minute() == lastMin {
						continue
					}
					if t.LastRun > 0 && nowSecs-t.LastRun < 60 {
						continue
					}
					if matches(t.Cron, now) {
						s.execute(t)
						s.setLastRun(t.ID, nowSecs)
						dirty = true
					}
				case "interval":
					if t.Extra.IntervalSeconds <= 0 {
						continue
					}
					if t.Extra.NextDue == 0 {
						s.setNextDue(t.ID, nowSecs+int64(t.Extra.IntervalSeconds))
						dirty = true
					} else if nowSecs >= t.Extra.NextDue {
						s.execute(t)
						s.setNextDue(t.ID, nowSecs+int64(t.Extra.IntervalSeconds))
						s.setLastRun(t.ID, nowSecs)
						dirty = true
					}
				case "once":
					if t.Extra.Executed || t.Extra.RunAt <= 0 {
						continue
					}
					if nowSecs >= t.Extra.RunAt {
						s.execute(t)
						s.markExecuted(t.ID, nowSecs)
						dirty = true
					}
				}
			}
			if now.Minute() != lastMin {
				lastMin = now.Minute()
			}
			if dirty {
				s.mu.Lock()
				if err := s.saveLocked(); err != nil {
					log.Printf("[CCGSL] 计划任务状态保存失败: %v", err)
				}
				s.mu.Unlock()
			}
		}
	}
}

// setLastRun / setNextDue / markExecuted 更新任务状态(内部加锁)。
func (s *Scheduler) setLastRun(id string, ts int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			s.tasks[i].LastRun = ts
			return
		}
	}
}

func (s *Scheduler) setNextDue(id string, ts int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			s.tasks[i].Extra.NextDue = ts
			return
		}
	}
}

func (s *Scheduler) markExecuted(id string, ts int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].ID == id {
			s.tasks[i].LastRun = ts
			s.tasks[i].Extra.Executed = true
			s.tasks[i].Extra.ExecutedAt = ts
			s.tasks[i].Enabled = false
			return
		}
	}
}

// ensureSubscriptions 为运行中的服务器建立输出订阅(用于 pattern 触发)。
func (s *Scheduler) ensureSubscriptions() {
	running := map[string]bool{}
	for _, rec := range s.svc.List() {
		if !rec.Running {
			continue
		}
		running[rec.Name] = true
		s.mu.Lock()
		_, exists := s.subs[rec.Name]
		s.mu.Unlock()
		if exists {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		ch, snap, ok := s.svc.Subscribe(ctx, rec.Name)
		if !ok {
			cancel()
			continue
		}
		item := &sub{ch: ch, cancel: cancel}
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			cancel()
			continue
		}
		s.subs[rec.Name] = item
		s.mu.Unlock()
		go s.consume(rec.Name, item, snap)
	}
	// 清理已停止服务器的订阅。
	s.mu.Lock()
	var stale []string
	for name := range s.subs {
		if !running[name] {
			stale = append(stale, name)
		}
	}
	for _, name := range stale {
		s.subs[name].cancel()
		delete(s.subs, name)
	}
	s.mu.Unlock()
}

// forget 摘掉一条已经死掉的订阅(通道死亡后由 consume 调用)。
// 只摘**自己那一条**:期间可能已经换上更新的订阅,按名字硬删会把它一起删掉。
func (s *Scheduler) forget(name string, item *sub) {
	s.mu.Lock()
	if cur, ok := s.subs[name]; ok && cur == item {
		delete(s.subs, name)
	}
	s.mu.Unlock()
	// 取消一次:通道是 Manager 关的(进程退出)时 ctx 还活着,不取消就留下 Subscribe
	// 里那条等 ctx.Done() 的 goroutine;已经取消过则是幂等的。
	item.cancel()
}

// consume 消费服务器输出,匹配 pattern 任务。
//
// 通道关闭(服务器进程退出 ⇒ Manager 关闭全部订阅通道)就把自己从 s.subs 摘掉:
// 否则「一个 tick 内 stop→start」会让 s.subs 留下一条死条目,ensureSubscriptions 认为
// 已经订阅而永不重建,该服务器的 pattern 任务就此静默失效。
func (s *Scheduler) consume(name string, item *sub, snap []byte) {
	defer s.forget(name, item)
	// 订阅时拿到的是控制台环形缓冲快照(连上先补历史,再收实时):必须一起过一遍匹配,
	// 否则启动输出早于第一次订阅的 pattern 任务会整段漏掉。
	if len(snap) > 0 {
		s.matchPattern(name, snap)
	}
	for {
		select {
		case <-s.stop:
			return
		case chunk, ok := <-item.ch:
			if !ok {
				return
			}
			s.matchPattern(name, chunk)
		}
	}
}

// matchPattern 用一段控制台输出匹配该服务器的 pattern 任务(快照与实时输出同一条路)。
func (s *Scheduler) matchPattern(name string, chunk []byte) {
	text := string(chunk)
	s.mu.Lock()
	tasks := append([]Task(nil), s.tasks...)
	last := map[string]int64{}
	for k, v := range s.lastPattern {
		last[k] = v
	}
	s.mu.Unlock()
	now := time.Now().Unix()
	for _, t := range tasks {
		if !t.Enabled || t.Type != "pattern" || t.Server != name {
			continue
		}
		if now-last[t.ID] < 30 {
			continue
		}
		re, err := regexp.Compile(t.Pattern)
		if err != nil || !re.MatchString(text) {
			continue
		}
		s.execute(t)
		s.mu.Lock()
		s.lastPattern[t.ID] = now
		s.mu.Unlock()
		s.setLastRun(t.ID, now)
	}
}
