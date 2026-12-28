package pluginmgr

import (
	"context"
	"sync"
	"time"
)

// pluginFanoutConcurrency bounds how many plugin plugins are queried in
// parallel for Catalog/Resolver fan-out (R-O1). One slow or rate-limited
// plugin must not serialize the whole aggregate response, while unbounded
// fan-out could stampede dozens of plugin processes on a small NAS.
const pluginFanoutConcurrency = 4

// fanOutRPC invokes fn for every index in [0, n) with bounded concurrency and
// an optional per-call timeout, returning per-index results and errors in the
// original input order so aggregation stays deterministic regardless of which
// plugin answers first. A single plugin failure never cancels siblings.
func fanOutRPC[T any](ctx context.Context, n, concurrency int, timeout time.Duration, fn func(ctx context.Context, i int) (T, error)) ([]T, []error) {
	results := make([]T, n)
	errs := make([]error, n)
	if n == 0 {
		return results, errs
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	if concurrency > n {
		concurrency = n
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			if err := ctx.Err(); err != nil {
				errs[i] = err
				return
			}
			cctx := ctx
			if timeout > 0 {
				var cancel context.CancelFunc
				cctx, cancel = context.WithTimeout(ctx, timeout)
				defer cancel()
			}
			results[i], errs[i] = fn(cctx, i)
		}(i)
	}
	wg.Wait()
	return results, errs
}
