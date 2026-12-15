package tools

// Result is the unified tool result returned by Invoke.
type Result struct {
	Content   string
	IsError   bool
	ErrorType string // runtime_error | timeout | cancelled | schema_error | permission_denied | rate_limited
}
