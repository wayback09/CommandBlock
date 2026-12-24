package agent

import (
	"errors"
	"fmt"
	"time"

	"dev.servebuilder.app/internal/netx"
)

const (
	chatAttempts       = 4
	listModelsAttempts = 3
	listModelsTimeout  = 15 * time.Second
	maxRetryWait       = 60 * time.Second
)

// isTransientNetError reports whether a request failed because of the network
// rather than because of the provider's answer.
func isTransientNetError(err error) bool {
	var se *StatusError
	return !errors.As(err, &se) && netx.IsTransient(err)
}

// explainNetError puts a readable sentence in front of network failures.
func explainNetError(err error) error {
	if !isTransientNetError(err) {
		return err
	}
	return fmt.Errorf("the AI provider did not respond (slow or unstable connection, or the provider is overloaded). Your API key was not rejected; try again or pick another model: %w", err)
}

// How long a request waits for the internet to come back, and how often it checks.
var (
	offlineLimit = 5 * time.Minute
	offlineRetry = 3 * time.Second
)
