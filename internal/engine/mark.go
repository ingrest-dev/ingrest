package engine

import (
	"context"

	"github.com/ingrest-dev/ingrest/internal/systemd"
)

func UnitMark(ctx context.Context, scope []string) (string, error) {
	const prop = "ActiveEnterTimestampMonotonic"
	units, err := systemd.ShowIn(ctx, scope, []string{prop}, "docker.service")
	if err != nil {
		return "", err
	}
	return units["docker.service"][prop], nil
}
