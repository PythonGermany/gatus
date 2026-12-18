package batching

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/config/endpoint"
)

type sentAlert struct {
	endpoint *endpoint.Endpoint
	alert    *alert.Alert
	result   *endpoint.Result
	resolved bool
}

type fakeSender struct {
	mutex sync.Mutex
	sent  []sentAlert
}

func (s *fakeSender) Send(ep *endpoint.Endpoint, a *alert.Alert, result *endpoint.Result, resolved bool) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.sent = append(s.sent, sentAlert{endpoint: ep, alert: a, result: result, resolved: resolved})
	return nil
}

func (s *fakeSender) get() []sentAlert {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return append([]sentAlert(nil), s.sent...)
}

func newConfig(t *testing.T, window time.Duration) *Config {
	t.Helper()
	cfg := &Config{Window: window, Providers: []alert.Type{alert.TypeCustom}}
	if err := cfg.ValidateAndSetDefaults(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newEvent(group, name string, alertType alert.Type) (*endpoint.Endpoint, *alert.Alert, *endpoint.Result) {
	description := "down"
	return &endpoint.Endpoint{Name: name, Group: group},
		&alert.Alert{Type: alertType, Description: &description},
		&endpoint.Result{Errors: []string{name + " unreachable"}}
}

func enqueue(t *testing.T, b *Batcher, s Sender, group, name string, resolved bool) {
	t.Helper()
	ep, a, result := newEvent(group, name, alert.TypeCustom)
	if !b.Enqueue(s, ep, a, result, resolved) {
		t.Fatal("expected alert to be queued")
	}
}

func waitFor(t *testing.T, s *fakeSender, count int) []sentAlert {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sent := s.get(); len(sent) >= count {
			return sent
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected %d sent alerts, got %d", count, len(s.get()))
	return nil
}

func TestConfig_ValidateAndSetDefaults(t *testing.T) {
	scenarios := []struct {
		name        string
		cfg         Config
		expectedErr error
	}{
		{name: "defaults", cfg: Config{Providers: []alert.Type{alert.TypeNtfy}}},
		{name: "negative-window", cfg: Config{Window: -time.Second, Providers: []alert.Type{alert.TypeNtfy}}, expectedErr: ErrInvalidWindow},
		{name: "no-providers", cfg: Config{}, expectedErr: ErrNoProviders},
		{name: "stateful-provider", cfg: Config{Providers: []alert.Type{alert.TypeNtfy, alert.TypePagerDuty}}, expectedErr: ErrUnsupportedProvider},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			err := scenario.cfg.ValidateAndSetDefaults()
			if !errors.Is(err, scenario.expectedErr) {
				t.Fatalf("expected error %v, got %v", scenario.expectedErr, err)
			}
			if err == nil && scenario.cfg.Window != DefaultWindow {
				t.Errorf("expected default window, got %s", scenario.cfg.Window)
			}
		})
	}
}

func TestBatcher_NilAndUnbatchedTypesAreNotHandled(t *testing.T) {
	sender := &fakeSender{}
	ep, a, result := newEvent("", "svc", alert.TypeCustom)
	var nilBatcher *Batcher
	if nilBatcher.Enqueue(sender, ep, a, result, false) {
		t.Error("nil batcher must not queue alerts")
	}
	nilBatcher.Stop()
	b := New(newConfig(t, time.Hour))
	ep, a, result = newEvent("", "svc", alert.TypeNtfy)
	if b.Enqueue(sender, ep, a, result, false) {
		t.Error("alert type not listed in providers must not be queued")
	}
	b.Stop()
	ep, a, result = newEvent("", "svc", alert.TypeCustom)
	if b.Enqueue(sender, ep, a, result, false) {
		t.Error("stopped batcher must not queue alerts")
	}
	if len(sender.get()) != 0 {
		t.Error("nothing should have been sent")
	}
}

func TestBatcher_Digest(t *testing.T) {
	sender := &fakeSender{}
	b := New(newConfig(t, 100*time.Millisecond))
	defer b.Stop()
	for _, name := range []string{"svc1", "svc2", "svc3"} {
		enqueue(t, b, sender, "server-a", name, false)
	}
	if len(sender.get()) != 0 {
		t.Fatal("expected nothing to be sent before the window closes")
	}
	waitFor(t, sender, 1)
	time.Sleep(50 * time.Millisecond)
	sent := sender.get()
	if len(sent) != 1 {
		t.Fatalf("expected a single digest, got %d alerts", len(sent))
	}
	digest := sent[0]
	if digest.endpoint.Name != "3 endpoints" || digest.endpoint.Group != "server-a" || digest.resolved {
		t.Errorf("unexpected digest endpoint %+v resolved=%v", digest.endpoint, digest.resolved)
	}
	if digest.alert.GetDescription() != "3 alerts triggered" {
		t.Errorf("unexpected digest description %q", digest.alert.GetDescription())
	}
	if len(digest.result.ConditionResults) != 3 || digest.result.ConditionResults[0].Condition != "server-a/svc1: down" || digest.result.ConditionResults[0].Success {
		t.Errorf("unexpected digest condition results %+v", digest.result.ConditionResults)
	}
	if len(digest.result.Errors) != 3 || !strings.HasPrefix(digest.result.Errors[2], "server-a/svc3: ") {
		t.Errorf("unexpected digest errors %v", digest.result.Errors)
	}
	// The window is closed, so the next alert opens a new one
	enqueue(t, b, sender, "server-a", "svc4", false)
	if sent := waitFor(t, sender, 2); sent[1].endpoint.Name != "svc4" {
		t.Fatalf("expected alert of the next window, got %+v", sent[1])
	}
}

func TestBatcher_SingleQueuedAlertIsSentUnmodified(t *testing.T) {
	sender := &fakeSender{}
	b := New(newConfig(t, 50*time.Millisecond))
	defer b.Stop()
	enqueue(t, b, sender, "server-a", "svc1", true)
	sent := waitFor(t, sender, 1)
	if sent[0].endpoint.Name != "svc1" || sent[0].alert.GetDescription() != "down" || !sent[0].resolved {
		t.Errorf("expected original alert, got %+v", sent[0])
	}
}

func TestBatcher_SplitsTriggeredAndResolvedAndDestinations(t *testing.T) {
	sender := &fakeSender{}
	b := New(newConfig(t, time.Hour))
	enqueue(t, b, sender, "server-a", "svc1", false)
	enqueue(t, b, sender, "server-a", "svc2", false)
	enqueue(t, b, sender, "server-a", "svc3", true)
	enqueue(t, b, sender, "server-a", "svc4", true)
	enqueue(t, b, sender, "server-b", "svc1", false)
	ep, a, result := newEvent("server-a", "svc5", alert.TypeCustom)
	a.ProviderOverride = map[string]any{"url": "https://example.org"}
	if !b.Enqueue(sender, ep, a, result, false) {
		t.Fatal("expected alert to be queued")
	}
	b.Stop() // flushes everything without waiting for the window
	sent := sender.get()
	if len(sent) != 4 {
		t.Fatalf("expected 4 alerts (2 digests for server-a, 1 for server-b, 1 for the override), got %d", len(sent))
	}
	names := map[string]int{}
	for _, s := range sent {
		key := s.endpoint.DisplayName()
		if s.resolved {
			key += " resolved"
		}
		names[key]++
	}
	for _, expected := range []string{"server-a/2 endpoints", "server-a/2 endpoints resolved", "server-b/svc1", "server-a/svc5"} {
		if names[expected] != 1 {
			t.Errorf("expected one alert %q, got %v", expected, names)
		}
	}
}
