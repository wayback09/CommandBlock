package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// StatusError is an HTTP error answered by the AI provider.
type StatusError struct {
	Code       int
	Body       string
	RetryAfter time.Duration
}

func newStatusError(resp *http.Response, body []byte) *StatusError {
	e := &StatusError{Code: resp.StatusCode, Body: string(body)}
	if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
		if secs, err := strconv.ParseFloat(v, 64); err == nil && secs > 0 {
			e.RetryAfter = time.Duration(secs * float64(time.Second))
		} else if at, err := http.ParseTime(v); err == nil {
			e.RetryAfter = time.Until(at)
		}
	}
	return e
}

// message returns the provider's own explanation, without the JSON around it.
func (e *StatusError) message() string {
	body := strings.TrimSpace(e.Body)
	raw := json.RawMessage(body)
	var list []json.RawMessage // Gemini wraps errors in an array
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		raw = list[0]
	}
	var env struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(raw, &env) == nil {
		msg := env.Message
		if s := decodeProviderError(env.Error); s != "" {
			msg = strings.Trim(s, `"`)
		}
		var detail struct {
			Metadata struct {
				Raw string `json:"raw"` // OpenRouter: what the upstream provider said
			} `json:"metadata"`
		}
		if json.Unmarshal(env.Error, &detail) == nil && detail.Metadata.Raw != "" {
			msg += " (" + detail.Metadata.Raw + ")"
		}
		if msg != "" {
			body = msg
		}
	}
	return cutText(body, 500)
}

func (e *StatusError) Error() string {
	if msg := e.message(); msg != "" {
		return fmt.Sprintf("AI provider returned HTTP %d: %s", e.Code, msg)
	}
	return fmt.Sprintf("AI provider returned HTTP %d", e.Code)
}

// dailyLimit reports a quota that waiting a minute will not fix.
func (e *StatusError) dailyLimit() bool {
	b := strings.ToLower(e.Body)
	return e.Code == http.StatusTooManyRequests &&
		(e.RetryAfter > maxRetryWait || strings.Contains(b, "per-day") || strings.Contains(b, "perday") || strings.Contains(b, "insufficient_quota"))
}

func (e *StatusError) retryable() bool {
	return (e.Code == http.StatusTooManyRequests && !e.dailyLimit()) || e.Code >= 500
}

func retryDelay(err error, attempt int) time.Duration {
	var se *StatusError
	if errors.As(err, &se) {
		if se.RetryAfter > 0 {
			return min(se.RetryAfter, maxRetryWait)
		}
		if se.Code == http.StatusTooManyRequests {
			return time.Duration(attempt) * 5 * time.Second
		}
	}
	return time.Duration(attempt) * time.Second
}

// FriendlyError explains a failed AI request and what to do about it.
func FriendlyError(err error) string {
	var se *StatusError
	if !errors.As(err, &se) {
		return err.Error()
	}
	var hint string
	switch {
	case se.dailyLimit():
		hint = "You have used up this provider's quota for now. Wait for it to reset, or switch provider or model in Settings."
	case se.Code == 429:
		hint = "The provider is limiting requests. Wait a minute, or pick a less busy model in Settings."
	case se.Code == 401:
		hint = "The provider rejected the API key. Check that the key belongs to the provider selected in Settings."
	case se.Code == 402:
		hint = "This model needs credit on your provider account. Pick a free model in Settings, or add credit."
	case se.Code == 403:
		hint = "Your key is not allowed to use this model. Check the provider's account settings or pick another model."
	case se.Code == 404:
		hint = "The model or address was not found. Load the models again in Settings and pick one from the list."
	case se.Code == 413:
		hint = "The request was too large for this model's limits. Pick a model with a larger context."
	case se.Code == 400 || se.Code == 422:
		hint = "This model did not accept the request. It may not support tool calling, so try another model."
	case se.Code >= 500:
		hint = "The provider is having problems. Try again shortly, or pick another model."
	default:
		return se.Error()
	}
	return hint + " (" + se.Error() + ")"
}

// cutText shortens s to at most n bytes without splitting a character.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}
