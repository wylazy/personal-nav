package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"
)

// Health checks are opt-in per link. Only links with MonitorEnabled set
// are ever requested by the background loop; ordinary bookmark links
// receive no monitoring traffic.

func normalizeMonitorSettings(link *Link) {
	if link.MonitorIntervalMinutes <= 0 {
		link.MonitorIntervalMinutes = 5
	}
	if link.MonitorTimeoutSeconds <= 0 {
		link.MonitorTimeoutSeconds = 5
	}
}

func validMonitorSettings(req linkRequest) bool {
	switch req.MonitorIntervalMinutes {
	case 0, 1, 5, 15, 30, 60:
	default:
		return false
	}
	switch req.MonitorTimeoutSeconds {
	case 0, 2, 5, 10, 15:
	default:
		return false
	}
	return true
}

func applyMonitorRequest(link *Link, req linkRequest) {
	changedTarget := link.URL != req.URL || link.MonitorEnabled != req.MonitorEnabled ||
		link.MonitorAllowAuth != req.MonitorAllowAuth
	link.MonitorEnabled = req.MonitorEnabled
	link.MonitorIntervalMinutes = req.MonitorIntervalMinutes
	link.MonitorTimeoutSeconds = req.MonitorTimeoutSeconds
	link.MonitorAllowAuth = req.MonitorAllowAuth
	normalizeMonitorSettings(link)
	if !link.MonitorEnabled {
		link.HealthStatus = ""
		link.HealthLatencyMS = 0
		link.HealthStatusCode = 0
		link.HealthCheckedAt = time.Time{}
		link.HealthError = ""
	} else if changedTarget {
		link.HealthStatus = "unknown"
		link.HealthLatencyMS = 0
		link.HealthStatusCode = 0
		link.HealthCheckedAt = time.Time{}
		link.HealthError = ""
	}
}

func (a *App) startHealthMonitor(ctx context.Context) {
	go func() {
		a.checkDueLinks(ctx)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.checkDueLinks(ctx)
			}
		}
	}()
}

func (a *App) checkDueLinks(ctx context.Context) {
	now := time.Now()
	a.store.mu.Lock()
	var due []string
	for _, link := range a.store.data.Links {
		if !link.MonitorEnabled {
			continue
		}
		interval := time.Duration(link.MonitorIntervalMinutes) * time.Minute
		if interval <= 0 {
			interval = 5 * time.Minute
		}
		if link.HealthCheckedAt.IsZero() || now.Sub(link.HealthCheckedAt) >= interval {
			due = append(due, link.ID)
		}
	}
	a.store.mu.Unlock()

	sem := make(chan struct{}, 4)
	for _, id := range due {
		id := id
		sem <- struct{}{}
		go func() {
			defer func() { <-sem }()
			a.checkLinkHealth(ctx, id)
		}()
	}
}

func (a *App) queueHealthCheck(id string) {
	go a.checkLinkHealth(context.Background(), id)
}

// checkLinkHealth performs one check if the link still exists and has
// monitoring enabled. It returns false when no check was performed.
func (a *App) checkLinkHealth(ctx context.Context, id string) bool {
	a.healthMu.Lock()
	if a.healthChecking == nil {
		a.healthChecking = map[string]bool{}
	}
	if a.healthChecking[id] {
		a.healthMu.Unlock()
		return false
	}
	a.healthChecking[id] = true
	a.healthMu.Unlock()
	defer func() {
		a.healthMu.Lock()
		delete(a.healthChecking, id)
		a.healthMu.Unlock()
	}()

	a.store.mu.Lock()
	var target Link
	found := false
	for _, link := range a.store.data.Links {
		if link.ID == id {
			target = link
			found = true
			break
		}
	}
	a.store.mu.Unlock()
	if !found || !target.MonitorEnabled {
		return false
	}
	normalizeMonitorSettings(&target)

	timeout := time.Duration(target.MonitorTimeoutSeconds) * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target.URL, nil)
	status := "offline"
	statusCode := 0
	errText := ""
	start := time.Now()
	if err != nil {
		errText = err.Error()
	} else {
		req.Header.Set("User-Agent", "private-nav health check")
		client := &http.Client{
			Timeout: timeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			errText = doErr.Error()
		} else {
			statusCode = resp.StatusCode
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			if (statusCode >= 200 && statusCode < 400) ||
				(target.MonitorAllowAuth && (statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden)) {
				status = "online"
			} else {
				errText = resp.Status
			}
		}
	}
	latency := time.Since(start).Milliseconds()
	if len(errText) > 240 {
		errText = errText[:240]
	}

	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	for i := range a.store.data.Links {
		link := &a.store.data.Links[i]
		if link.ID != id {
			continue
		}
		// The link may have been edited or monitoring disabled while
		// the request was in flight; do not overwrite newer settings
		// with a result for the old target.
		if !link.MonitorEnabled || link.URL != target.URL {
			return true
		}
		link.HealthStatus = status
		link.HealthLatencyMS = latency
		link.HealthStatusCode = statusCode
		link.HealthCheckedAt = time.Now()
		link.HealthError = strings.TrimSpace(errText)
		_ = a.store.saveLocked()
		return true
	}
	return true
}

type healthStatusView struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	LatencyMS  int64     `json:"latencyMs"`
	StatusCode int       `json:"statusCode"`
	CheckedAt  time.Time `json:"checkedAt,omitempty"`
	Error      string    `json:"error,omitempty"`
}

func (a *App) handleHealthStatuses(w http.ResponseWriter, r *http.Request) {
	a.store.mu.Lock()
	statuses := make([]healthStatusView, 0)
	for _, link := range a.store.data.Links {
		if !link.MonitorEnabled {
			continue
		}
		status := link.HealthStatus
		if status == "" {
			status = "unknown"
		}
		statuses = append(statuses, healthStatusView{
			ID: link.ID, Status: status, LatencyMS: link.HealthLatencyMS,
			StatusCode: link.HealthStatusCode, CheckedAt: link.HealthCheckedAt,
			Error: link.HealthError,
		})
	}
	a.store.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"statuses": statuses})
}

func (a *App) handleCheckLinkPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a.store.mu.Lock()
	enabled := false
	for _, link := range a.store.data.Links {
		if link.ID == id && link.MonitorEnabled {
			enabled = true
			break
		}
	}
	a.store.mu.Unlock()
	if !enabled {
		redirectErr(w, r, "/", "这个链接没有开启状态检测")
		return
	}
	a.queueHealthCheck(id)
	redirectMsg(w, r, "/", "正在检测服务状态")
}
