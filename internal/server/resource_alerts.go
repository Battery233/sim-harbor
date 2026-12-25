package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Battery233/sim-harbor/internal/diagnostics"
	"github.com/Battery233/sim-harbor/internal/fileops"
	"golang.org/x/sys/unix"
)

// No client identifiers, URLs or request bodies are retained.
type trafficCounters struct {
	requests, httpFull, uploads, rejections atomic.Uint64
	tcpRejected, tcpFull, tcpInvalid        atomic.Uint64
}

// ConnectionLimit is per listener. Count idle and pre-header connections too.
func (s *Server) ConnectionLimit(limit int) func(net.Conn, http.ConnState) {
	var active atomic.Int64
	return func(conn net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			if active.Add(1) > int64(limit) {
				s.traffic.httpFull.Add(1)
				conn.Close()
			}
		case http.StateClosed, http.StateHijacked:
			active.Add(-1)
		}
	}
}

func processCPU() (time.Duration, error) {
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &usage); err != nil {
		return 0, err
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano()), nil
}

type resourceMonitor struct {
	busyMinutes int
	next        map[string]time.Time
}

func (m *resourceMonitor) observe(t *trafficCounters, cpu float64, free uint64, diskErr error) map[string]string {
	issues := make(map[string]string)
	if cpu >= 0.4 {
		m.busyMinutes++
	} else {
		m.busyMinutes = 0
	}
	if m.busyMinutes >= 2 {
		issues["cpu"] = fmt.Sprintf("进程 CPU 连续两分钟偏高，最近一分钟占单核 %.0f%%", cpu*100)
	}
	if diskErr != nil {
		issues["disk"] = "无法读取数据盘剩余空间"
	} else if free < 1<<30 {
		issues["disk"] = fmt.Sprintf("数据盘仅剩 %d MiB，低于 512 MiB 暂停写入新录音", free>>20)
	}
	requests, full := t.requests.Swap(0), t.httpFull.Swap(0)
	if requests >= 1200 || full >= 5 {
		issues["http"] = fmt.Sprintf("HTTP 请求 %d 次，超出连接上限 %d 次", requests, full)
	}
	uploads, rejected := t.uploads.Swap(0), t.rejections.Swap(0)
	if uploads >= 30 || rejected >= 10 {
		issues["audio"] = fmt.Sprintf("录音上传请求 %d 次，拒收 %d 次", uploads, rejected)
	}
	tcp := t.tcpRejected.Swap(0) + t.tcpFull.Swap(0) + t.tcpInvalid.Swap(0)
	if tcp >= 30 {
		issues["tcp"] = fmt.Sprintf("设备 TCP 来源、连接上限或协议异常 %d 次", tcp)
	}
	return issues
}

// RunResourceAlerts is independent of both ingestion and the SMS notification queue.
func (s *Server) RunResourceAlerts(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	monitor := resourceMonitor{next: make(map[string]time.Time)}
	last, lastErr := processCPU()
	previous := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			current, err := processCPU()
			var cpu float64
			if err == nil && lastErr == nil && now.After(previous) {
				cpu = float64(current-last) / float64(now.Sub(previous))
			}
			last, lastErr, previous = current, err, now
			free, diskErr := fileops.AvailableBytes(s.Config.DataDir)
			issues := monitor.observe(&s.traffic, cpu, free, diskErr)
			s.reportResources(ctx, &monitor, now, issues)
		}
	}
}

func (s *Server) reportResources(ctx context.Context, m *resourceMonitor, now time.Time, issues map[string]string) {
	var messages, keys []string
	for _, key := range []string{"disk", "cpu", "http", "audio", "tcp"} {
		if message, ok := issues[key]; ok && !now.Before(m.next[key]) {
			keys = append(keys, key)
			messages = append(messages, message)
		}
	}
	if len(keys) == 0 {
		return
	}
	for _, key := range keys {
		m.next[key] = now.Add(30 * time.Minute)
		s.Logs.Record("resource_"+key, diagnostics.Fields{})
	}
	if !s.Config.AlertsEnabled() || s.Config.BarkKey == "" {
		return
	}
	blocked, err := s.Store.RestoreBlocked(ctx)
	if err == nil && blocked {
		return
	}
	if err == nil {
		ok, outcome := s.sendPush(ctx, map[string]any{
			"device_key": s.Config.BarkKey, "title": "SIMHarbor 运行异常",
			"body": strings.Join(messages, "；"), "group": "SIM 运行提醒", "url": s.Config.PublicURL,
		})
		if ok {
			s.Logs.Record("resource_notified", diagnostics.Fields{Outcome: outcome})
			return
		}
	}
	s.Logs.Record("resource_notify_failed", diagnostics.Fields{})
	for _, key := range keys {
		m.next[key] = now.Add(5 * time.Minute)
	}
}
