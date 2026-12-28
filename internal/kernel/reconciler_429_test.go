package kernel

import "testing"

func TestRecordIfRateLimitedRequires429StatusContext(t *testing.T) {
	r := &Reconciler{}
	// Unrelated numeric IDs containing 429 must not be classified as rate limits.
	for _, msg := range []string{
		"resource 14291 unavailable",
		"work id 4290 not found",
		"tmdb item 429123 missing",
		"episode 429",
	} {
		if r.recordIfRateLimited("p", &simpleError{msg}) {
			t.Errorf("ordinary error %q was misclassified as rate limit", msg)
		}
	}
	for _, msg := range []string{
		"HTTP 429",
		"status 429",
		"upstream returned status code 429",
		"error: 429 Too Many Requests",
		"429 rate limited",
		"resourceexhausted: quota",
	} {
		if !r.recordIfRateLimited("p", &simpleError{msg}) {
			t.Errorf("status error %q was not classified as rate limit", msg)
		}
	}
}

type simpleError struct{ s string }

func (e *simpleError) Error() string { return e.s }
