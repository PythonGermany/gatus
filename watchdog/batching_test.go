package watchdog

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TwiN/gatus/v5/alerting"
	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/alerting/batching"
	"github.com/TwiN/gatus/v5/alerting/provider/custom"
	"github.com/TwiN/gatus/v5/config/endpoint"
)

func TestHandleAlertingWithBatching(t *testing.T) {
	t.Setenv("MOCK_ALERT_PROVIDER", "false")
	var mutex sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mutex.Lock()
		bodies = append(bodies, string(body))
		mutex.Unlock()
	}))
	defer server.Close()
	getBodies := func() []string {
		mutex.Lock()
		defer mutex.Unlock()
		return append([]string(nil), bodies...)
	}
	alertingConfig := &alerting.Config{
		Batching: &batching.Config{Window: 200 * time.Millisecond, Providers: []alert.Type{alert.TypeCustom}},
		Custom: &custom.AlertProvider{DefaultConfig: custom.Config{
			URL:  server.URL,
			Body: "[ENDPOINT_GROUP]/[ENDPOINT_NAME] [ALERT_TRIGGERED_OR_RESOLVED] [RESULT_CONDITIONS]",
		}},
	}
	if err := alertingConfig.Batching.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	startAlertBatcher(alertingConfig)
	defer stopAlertBatcher()

	enabled := true
	var endpoints []*endpoint.Endpoint
	for _, name := range []string{"svc1", "svc2", "svc3"} {
		endpoints = append(endpoints, &endpoint.Endpoint{
			Name:   name,
			Group:  "server-a",
			URL:    "https://example.com",
			Alerts: []*alert.Alert{{Type: alert.TypeCustom, Enabled: &enabled, SendOnResolved: &enabled, FailureThreshold: 1, SuccessThreshold: 1}},
		})
	}
	for _, ep := range endpoints {
		HandleAlerting(ep, &endpoint.Result{Success: false}, alertingConfig)
		if !ep.Alerts[0].Triggered {
			t.Errorf("alert of %s should be marked as triggered once queued", ep.Name)
		}
	}
	if len(getBodies()) != 0 {
		t.Fatal("expected nothing to be sent before the window closes")
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(getBodies()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	sent := getBodies()
	if len(sent) != 1 {
		t.Fatalf("expected one digest, got %d: %v", len(sent), sent)
	}
	for _, expected := range []string{"server-a/3 endpoints TRIGGERED", "server-a/svc1", "server-a/svc3"} {
		if !strings.Contains(sent[0], expected) {
			t.Errorf("expected digest %q to contain %q", sent[0], expected)
		}
	}
	// Resolved alerts still pending when monitoring stops are sent on shutdown
	for _, ep := range endpoints {
		HandleAlerting(ep, &endpoint.Result{Success: true}, alertingConfig)
	}
	stopAlertBatcher()
	sent = getBodies()
	if len(sent) != 2 || !strings.Contains(sent[1], "server-a/3 endpoints RESOLVED") {
		t.Fatalf("expected a resolved digest on shutdown, got %v", sent)
	}
}
