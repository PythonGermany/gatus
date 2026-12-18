package watchdog

import (
	"sync/atomic"

	"github.com/TwiN/gatus/v5/alerting"
	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/alerting/batching"
	"github.com/TwiN/gatus/v5/config/endpoint"
)

// alertBatcher is replaced on every config reload while monitoring goroutines and the API may still send alerts
var alertBatcher atomic.Pointer[batching.Batcher]

func startAlertBatcher(alertingConfig *alerting.Config) {
	if alertingConfig == nil {
		return
	}
	alertBatcher.Store(batching.New(alertingConfig.Batching))
}

// stopAlertBatcher sends all pending batched alerts
func stopAlertBatcher() {
	alertBatcher.Swap(nil).Stop()
}

// sendAlert hands the alert to the batcher if its type is batched, and sends it directly otherwise
func sendAlert(sender batching.Sender, ep *endpoint.Endpoint, a *alert.Alert, result *endpoint.Result, resolved bool) error {
	if alertBatcher.Load().Enqueue(sender, ep, a, result, resolved) {
		return nil
	}
	return sender.Send(ep, a, result, resolved)
}
