package llm

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// StatusError is a failure reported by the model server.
type StatusError struct {
	// Code is the status code. It is 0 if the server had already answered with
	// a success and then failed, without giving a code, while replying.
	Code   int
	Detail string
	// RetryAfter is how long the server asked for before another attempt, or 0
	// if it did not say.
	RetryAfter time.Duration
	// NoRetry means the server said that another attempt is of no use.
	NoRetry bool
}

func (e *StatusError) Error() string {
	if e.Code == 0 {
		return "model reply failed: " + e.Detail
	}
	return "model returned status " + strconv.Itoa(e.Code) + ": " + e.Detail
}

// Retryable reports whether sending the same request again could succeed.
// A 5xx status means the server failed, not that the request was wrong. A
// common cause with local models is the model writing a tool call the server
// cannot parse; since output varies from one attempt to the next, a second
// try usually produces a valid one. A timeout or a rate limit passes too.
// Other 4xx statuses do not, such as 402 from a provider when credit runs out.
func (e *StatusError) Retryable() bool {
	return !e.NoRetry && (e.Code == 0 || e.Code >= 500 || e.Code == http.StatusRequestTimeout || e.RateLimited())
}

// RateLimited reports whether the server refused because it has been asked too
// much, and not because anything went wrong.
func (e *StatusError) RateLimited() bool { return e.Code == http.StatusTooManyRequests }

// statusError reports a failed request, keeping only the start of a long body.
func statusError(status int, detail string) error {
	if len(detail) > 500 {
		detail = detail[:500] + "..."
	}
	return &StatusError{Code: status, Detail: detail}
}

// advised adds what the headers of the response say about trying again to an
// error that came of it. Any other error, or none, is returned as it is.
func advised(err error, header http.Header) error {
	var status *StatusError
	if errors.As(err, &status) {
		status.RetryAfter = retryAfter(header.Get("Retry-After"), time.Now())
		status.NoRetry = strings.EqualFold(strings.TrimSpace(header.Get("X-Should-Retry")), "false")
	}
	return err
}

// retryAfter reads a Retry-After header: a number of seconds or a date. What it
// cannot read counts as not there.
func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil {
		const year = 365 * 24 * 3600 // so that it cannot overflow
		return time.Duration(min(max(seconds, 0), year)) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}
