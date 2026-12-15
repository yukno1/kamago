package tools

// RateLimitedError is the tools/errors.py RateLimitedError equivalent. Its
// error class is retried by the invocation pipeline (§5.4 step 6/7).
type RateLimitedError struct {
	Message string
}

func (e *RateLimitedError) Error() string { return e.Message }
