package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestHealthCheckOnlyForEnabledLinks(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	app, _ := testApp(t)
	app.store.data.Links = []Link{
		{ID: "enabled", Name: "Enabled", URL: server.URL, MonitorEnabled: true, MonitorIntervalMinutes: 5, MonitorTimeoutSeconds: 2},
		{ID: "disabled", Name: "Disabled", URL: server.URL},
	}
	if err := app.store.saveLocked(); err != nil {
		t.Fatal(err)
	}

	if app.checkLinkHealth(context.Background(), "disabled") {
		t.Fatal("disabled link should not be checked")
	}
	if hits.Load() != 0 {
		t.Fatalf("disabled link received %d checks", hits.Load())
	}
	if !app.checkLinkHealth(context.Background(), "enabled") {
		t.Fatal("enabled link was not checked")
	}
	if hits.Load() != 1 {
		t.Fatalf("enabled link received %d checks", hits.Load())
	}
	got := app.store.data.Links[0]
	if got.HealthStatus != "online" || got.HealthStatusCode != http.StatusNoContent || got.HealthCheckedAt.IsZero() {
		t.Fatalf("unexpected health result: %+v", got)
	}
}

func TestHealthCheckAuthStatusOption(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	app, _ := testApp(t)
	app.store.data.Links = []Link{{
		ID: "auth", Name: "Auth", URL: server.URL, MonitorEnabled: true,
		MonitorIntervalMinutes: 5, MonitorTimeoutSeconds: 2,
	}}
	if err := app.store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	app.checkLinkHealth(context.Background(), "auth")
	if app.store.data.Links[0].HealthStatus != "offline" {
		t.Fatalf("401 without allow-auth = %q", app.store.data.Links[0].HealthStatus)
	}

	app.store.data.Links[0].MonitorAllowAuth = true
	app.checkLinkHealth(context.Background(), "auth")
	if app.store.data.Links[0].HealthStatus != "online" {
		t.Fatalf("401 with allow-auth = %q", app.store.data.Links[0].HealthStatus)
	}
}
