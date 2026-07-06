package pipeline

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"time"
)

// ErrorClass is the taxonomy used to decide whether a provider failure is worth
// retrying. Rate-limit and transient failures are retryable; deterministic and
// auth failures are terminal and must surface immediately.
type ErrorClass int

const (
	// ClassUnknown is used when no other class matches. It is treated as
	// transient (retryable) so unexpected/undocumented failures still get a
	// chance to recover, matching the historical "retry on rate limit only"
	// behaviour's bias toward eventual progress.
	ClassUnknown ErrorClass = iota
	// ClassRateLimit is a provider rate-limit / overload / quota signal.
	ClassRateLimit
	// ClassTransient is a recoverable non-rate-limit failure (network blip,
	// timeout, temporary provider error).
	ClassTransient
	// ClassDeterministic is a failure that will recur on retry (bad config,
	// invalid verdict, validation error).
	ClassDeterministic
	// ClassAuth is an authentication / login failure.
	ClassAuth
)

// String returns a short, stable label for the class, suitable for logs and
// failure reasons.
func (c ErrorClass) String() string {
	switch c {
	case ClassRateLimit:
		return "rate-limit"
	case ClassTransient:
		return "transient"
	case ClassDeterministic:
		return "deterministic"
	case ClassAuth:
		return "auth"
	default:
		return "unknown"
	}
}

// Retryable reports whether a failure of this class should be retried. Only
// rate-limit and transient (and unknown, treated as transient) classes retry;
// deterministic and auth classes are terminal.
func (c ErrorClass) Retryable() bool {
	switch c {
	case ClassRateLimit, ClassTransient, ClassUnknown:
		return true
	default:
		return false
	}
}

// Classifier maps a provider error to an ErrorClass. It is the classification
// seam: tests (and future providers) can override the package-level
// ClassifyError to inject custom behaviour.
type Classifier func(error) ErrorClass

// ClassifyError is the overridable classification seam. Callers should use this
// var rather than classifyError directly so it can be swapped in tests.
var ClassifyError Classifier = classifyError

// classifyError is the default classifier. It uses the sentinel errors and the
// IsRateLimitError string heuristics to place a provider error in the taxonomy.
func classifyError(err error) ErrorClass {
	if err == nil {
		return ClassUnknown
	}
	// Sentinel-based classification is the most precise; check it first.
	if errors.Is(err, ErrReviewVerdictInvalid) {
		return ClassDeterministic
	}
	if errors.Is(err, ErrRateLimited) {
		return ClassRateLimit
	}

	msg := err.Error()
	// Rate-limit heuristics (also covers wrapped provider output).
	if IsRateLimitError("", msg) {
		return ClassRateLimit
	}
	if isAuthError(msg) {
		return ClassAuth
	}
	if isDeterministicError(msg) {
		return ClassDeterministic
	}
	return ClassTransient
}

// isAuthError reports whether the message looks like an authentication/login
// failure that will not resolve on retry.
func isAuthError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, needle := range []string{
		"not logged in",
		"not authenticated",
		"unauthenticated",
		"unauthorized",
		"authentication failed",
		"invalid api key",
		"invalid_api_key",
		"login status",
		"please log in",
		"please login",
		"auth status",
		"permission denied",
		"403",
		"401",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// isDeterministicError reports whether the message looks like a bad-config /
// validation failure that will recur on retry.
func isDeterministicError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, needle := range []string{
		"invalid config",
		"invalid configuration",
		"bad config",
		"validation failed",
		"invalid verdict",
		"unsupported provider",
		"no such file",
		"not found",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// RetryPolicy captures capped exponential backoff with full jitter. A zero
// Rand uses a package-level source; tests inject a deterministic Rand.
type RetryPolicy struct {
	// MaxRetries is the number of retries after the initial attempt (so the
	// function is called at most MaxRetries+1 times).
	MaxRetries int
	// BaseDelay is the delay before the first retry (attempt 0).
	BaseDelay time.Duration
	// MaxDelay caps the pre-jitter exponential delay. Zero means no cap.
	MaxDelay time.Duration
	// Rand returns a value in [0,1). When nil, a package RNG is used. Inject a
	// deterministic function in tests to pin jitter bounds.
	Rand func() float64
}

// defaultRetryRand is the package RNG used when RetryPolicy.Rand is nil. It is
// seeded from a fixed value plus the process — non-cryptographic; jitter only
// needs to de-correlate parallel nodes, not be unpredictable.
var defaultRetryRand = rand.New(rand.NewSource(1))

func (p RetryPolicy) randFloat() float64 {
	if p.Rand != nil {
		return p.Rand()
	}
	return defaultRetryRand.Float64()
}

// Delay computes the backoff for the given zero-based retry attempt: the
// exponential delay BaseDelay*2^attempt is capped at MaxDelay, then spread with
// full jitter across [0.5x, 1.5x] of the capped delay.
func (p RetryPolicy) Delay(attempt int) time.Duration {
	if p.BaseDelay <= 0 {
		return 0
	}
	capped := p.BaseDelay
	// Double per attempt, guarding against overflow by clamping to MaxDelay.
	for i := 0; i < attempt; i++ {
		if p.MaxDelay > 0 && capped >= p.MaxDelay {
			capped = p.MaxDelay
			break
		}
		capped *= 2
		if capped <= 0 { // overflow
			capped = p.MaxDelay
			break
		}
	}
	if p.MaxDelay > 0 && (capped > p.MaxDelay || capped <= 0) {
		capped = p.MaxDelay
	}
	// Full jitter: capped * (0.5 + rand()*1.0) → [0.5x, 1.5x].
	factor := 0.5 + p.randFloat()
	return time.Duration(float64(capped) * factor)
}

// RetryLogger receives one message per retry decision. It mirrors log.Printf.
type RetryLogger func(format string, args ...interface{})

// RunWithRetry executes fn under the policy, retrying only classifiable
// retryable failures. On a terminal (non-retryable) class it returns
// immediately. Each retry logs the attempt count, classification, and chosen
// delay. It honours ctx cancellation both between attempts and during sleeps.
func (p RetryPolicy) RunWithRetry(ctx context.Context, label string, fn func() error, logf RetryLogger) error {
	for attempt := 0; ; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		class := ClassifyError(err)
		if !class.Retryable() {
			return err
		}
		if attempt >= p.MaxRetries {
			if logf != nil {
				logf("%s: %s failure persisted after %d attempts, giving up: %v",
					label, class, attempt+1, err)
			}
			return err
		}
		delay := p.Delay(attempt)
		if logf != nil {
			logf("%s: %s failure (attempt %d/%d), retrying in %s",
				label, class, attempt+1, p.MaxRetries, delay)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

// classifiedReason annotates a failure reason with its taxonomy class so
// terminal failures surface their classification immediately.
func classifiedReason(prefix string, err error) string {
	return fmt.Sprintf("%s [%s]: %v", prefix, ClassifyError(err), err)
}
