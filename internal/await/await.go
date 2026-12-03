package await

import "context"

func Do[T any](ctx context.Context, op func() (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := op()
		done <- result{value, err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

func Run(ctx context.Context, op func() error) error {
	_, err := Do(ctx, func() (struct{}, error) { return struct{}{}, op() })
	return err
}
