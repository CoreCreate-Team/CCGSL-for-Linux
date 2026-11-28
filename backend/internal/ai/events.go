package ai

import (
	"context"
	"fmt"
	"os"
	"time"
)

func (s *Session) publish(ev Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (s *Session) publishAll(evs ...Event) {
	for _, ev := range evs {
		s.publish(ev)
	}
}

func (s *Session) Subscribe(ctx context.Context) <-chan Event {
	ch := make(chan Event, 64)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	return ch
}

func (s *Session) Snapshot() ([]Msg, bool, *OpCard) {
	h, busy, op, _ := s.SnapshotWithPlan()
	return h, busy, op
}

func (s *Session) SnapshotWithPlan() ([]Msg, bool, *OpCard, *Plan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := append([]Msg(nil), s.history...)
	var op *OpCard
	if s.op != nil && s.op.card != nil {
		cp := *s.op.card
		op = &cp
	}
	var plan *Plan
	if s.plan != nil {
		cp := *s.plan
		plan = &cp
	}
	return h, s.busy, op, plan
}

func (s *Session) Clear() {
	s.mu.Lock()
	s.history = nil
	s.op = nil
	s.plan = nil
	s.handledOps = map[string]time.Time{}
	s.recentOps = nil
	s.grant = nil
	s.run = nil
	s.lastRun = nil
	s.mu.Unlock()
	_ = os.Remove(s.historyPath())
	s.publishAll(
		Event{Kind: "history", Data: []Msg{}},
		Event{Kind: "plan", Data: nil},
		Event{Kind: "op", Data: nil},
		Event{Kind: "run", Data: nil},
	)
}

func (s *Session) AnalyzeServer(name string) {
	s.Send(fmt.Sprintf("请分析服务器「%s」的最新日志:自行读取服务器日志,定位报错原因,并给出解决方案。", name))
}

func (s *Session) histCopy() []Msg {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Msg(nil), s.history...)
}
