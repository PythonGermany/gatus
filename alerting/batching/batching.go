// Package batching collects alerts sent within a time window and sends them as a single digest per destination.
package batching

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/logr"
)

const DefaultWindow = 2 * time.Minute

var (
	ErrInvalidWindow       = errors.New("alerting.batching.window must be positive")
	ErrNoProviders         = errors.New("alerting.batching.providers must contain at least one alert type")
	ErrUnsupportedProvider = errors.New("alert type does not support batching, because it tracks each endpoint's incident individually")

	// statefulTypes open and close an incident, issue or task per endpoint, which a digest would break
	statefulTypes = map[alert.Type]bool{
		alert.TypeClickUp:    true,
		alert.TypeGitea:      true,
		alert.TypeGitHub:     true,
		alert.TypeGitLab:     true,
		alert.TypeIncidentIO: true,
		alert.TypeOpsgenie:   true,
		alert.TypePagerDuty:  true,
	}
)

// Config is the configuration for batching alerts
type Config struct {
	// Window is how long alerts are collected before they are sent as a digest
	Window time.Duration `yaml:"window,omitempty"`

	// Providers is the list of alert types whose alerts are batched
	Providers []alert.Type `yaml:"providers"`
}

// ValidateAndSetDefaults validates the configuration and sets the default value of fields that have one
func (c *Config) ValidateAndSetDefaults() error {
	if c.Window == 0 {
		c.Window = DefaultWindow
	}
	if c.Window < 0 {
		return ErrInvalidWindow
	}
	if len(c.Providers) == 0 {
		return ErrNoProviders
	}
	for _, alertType := range c.Providers {
		if statefulTypes[alertType] {
			return fmt.Errorf("%w: %s", ErrUnsupportedProvider, alertType)
		}
	}
	return nil
}

// Sender is the subset of provider.AlertProvider needed to send alerts
type Sender interface {
	Send(ep *endpoint.Endpoint, alert *alert.Alert, result *endpoint.Result, resolved bool) error
}

type event struct {
	sender   Sender
	endpoint *endpoint.Endpoint
	alert    alert.Alert // copy, because the original's Triggered field keeps changing
	result   *endpoint.Result
	resolved bool
}

type window struct {
	timer  *time.Timer
	events []*event
}

// Batcher collects alerts per destination (alert type, endpoint group and provider override) and sends them when the
// destination's window closes
type Batcher struct {
	config  *Config
	types   map[alert.Type]bool
	mutex   sync.Mutex
	windows map[string]*window
	stopped bool
}

// New creates a Batcher, or returns nil if cfg is nil. A nil Batcher batches nothing.
func New(cfg *Config) *Batcher {
	if cfg == nil {
		return nil
	}
	types := make(map[alert.Type]bool, len(cfg.Providers))
	for _, alertType := range cfg.Providers {
		types[alertType] = true
	}
	return &Batcher{config: cfg, types: types, windows: make(map[string]*window)}
}

// Enqueue queues the alert until its destination's window closes if its type is configured for batching. It returns
// false if the alert was not queued and must be sent by the caller.
func (b *Batcher) Enqueue(sender Sender, ep *endpoint.Endpoint, a *alert.Alert, result *endpoint.Result, resolved bool) bool {
	if b == nil || !b.types[a.Type] {
		return false
	}
	key := string(a.Type) + "\x00" + ep.Group + "\x00" + string(a.ProviderOverrideAsBytes())
	b.mutex.Lock()
	defer b.mutex.Unlock()
	if b.stopped {
		return false
	}
	w, exists := b.windows[key]
	if !exists {
		w = &window{timer: time.AfterFunc(b.config.Window, func() { b.flush(key) })}
		b.windows[key] = w
	}
	w.events = append(w.events, &event{sender: sender, endpoint: ep, alert: *a, result: result, resolved: resolved})
	return true
}

// Stop sends all pending alerts and makes the Batcher hand all further alerts back to the caller
func (b *Batcher) Stop() {
	if b == nil {
		return
	}
	b.mutex.Lock()
	b.stopped = true
	windows := b.windows
	b.windows = make(map[string]*window)
	b.mutex.Unlock()
	for _, w := range windows {
		w.timer.Stop()
		send(w.events)
	}
}

func (b *Batcher) flush(key string) {
	b.mutex.Lock()
	w, exists := b.windows[key]
	delete(b.windows, key)
	b.mutex.Unlock()
	if exists {
		send(w.events)
	}
}

// send sends triggered and resolved alerts separately, each as the original alert if there is only one
func send(events []*event) {
	var triggered, resolved []*event
	for _, e := range events {
		if e.resolved {
			resolved = append(resolved, e)
		} else {
			triggered = append(triggered, e)
		}
	}
	for _, group := range [][]*event{triggered, resolved} {
		var err error
		switch len(group) {
		case 0:
			continue
		case 1:
			err = group[0].send()
		default:
			err = sendDigest(group)
		}
		if err != nil {
			logr.Errorf("[batching.send] Failed to send %d batched %s alert(s): %s", len(group), group[0].alert.Type, err.Error())
		}
	}
}

func (e *event) send() error {
	return e.sender.Send(e.endpoint, &e.alert, e.result, e.resolved)
}

// sendDigest sends one alert that lists every endpoint of the group as a condition result
func sendDigest(events []*event) error {
	first := events[0]
	state := "triggered"
	if first.resolved {
		state = "resolved"
	}
	digestAlert := first.alert
	description := fmt.Sprintf("%d alerts %s", len(events), state)
	digestAlert.Description = &description
	digestEndpoint := &endpoint.Endpoint{Name: fmt.Sprintf("%d endpoints", len(events)), Group: first.endpoint.Group}
	digestResult := &endpoint.Result{Success: first.resolved, Timestamp: time.Now()}
	for _, e := range events {
		condition := e.endpoint.DisplayName()
		if len(e.alert.GetDescription()) > 0 {
			condition += ": " + e.alert.GetDescription()
		}
		digestResult.ConditionResults = append(digestResult.ConditionResults, &endpoint.ConditionResult{Condition: condition, Success: e.resolved})
		if len(e.result.Errors) > 0 {
			digestResult.Errors = append(digestResult.Errors, e.endpoint.DisplayName()+": "+strings.Join(e.result.Errors, "; "))
		}
	}
	return first.sender.Send(digestEndpoint, &digestAlert, digestResult, first.resolved)
}
