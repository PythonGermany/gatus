package config

import (
	"errors"
	"testing"

	"github.com/TwiN/gatus/v5/alerting/batching"
)

func TestParseAndValidateConfigBytesWithAlertingBatching(t *testing.T) {
	config, err := parseAndValidateConfigBytes([]byte(`
alerting:
  batching:
    providers: [ntfy]
  ntfy:
    topic: gatus
endpoints:
  - name: website
    url: https://twin.sh/health
    alerts:
      - type: ntfy
    conditions:
      - "[STATUS] == 200"
`))
	if err != nil {
		t.Fatal("expected no error, got", err.Error())
	}
	cfg := config.Alerting.Batching
	if cfg == nil || cfg.Window != batching.DefaultWindow || len(cfg.Providers) != 1 {
		t.Errorf("expected batching config with defaults, got %+v", cfg)
	}
	if config.Alerting.GetAlertingProviderByAlertType("batching") != nil {
		t.Error("batching must not be mistaken for an alerting provider")
	}
}

func TestParseAndValidateConfigBytesWithAlertingBatchingOfStatefulProvider(t *testing.T) {
	_, err := parseAndValidateConfigBytes([]byte(`
alerting:
  batching:
    providers: [pagerduty]
  pagerduty:
    integration-key: "00000000000000000000000000000000"
endpoints:
  - name: website
    url: https://twin.sh/health
    conditions:
      - "[STATUS] == 200"
`))
	if !errors.Is(err, batching.ErrUnsupportedProvider) {
		t.Fatalf("expected %v, got %v", batching.ErrUnsupportedProvider, err)
	}
}
